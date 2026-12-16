// Converts a CTS-Lite CSV dataset into a SQLite database

// Usage:
//   go run build-db.go <input.csv> <output.db>

package main

import (
	"ctslite/model"
	"ctslite/synonyms"
	"database/sql"
	"encoding/csv"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

const batchSize = 100_000

func main() {
	if len(os.Args) != 3 {
		log.Fatalf("Usage: build-db <input.csv> <output.db>")
	}
	csvPath := os.Args[1]
	dbPath := os.Args[2]

	if err := run(csvPath, dbPath); err != nil {
		log.Fatalf("build-db failed: %v", err)
	}
}

func run(csvPath, dbPath string) error {
	start := time.Now()

	f, err := os.Open(csvPath)
	if err != nil {
		return fmt.Errorf("failed to open CSV: %w", err)
	}
	defer f.Close()

	// If the database already exists, warn the user and exit
	if _, err := os.Stat(dbPath); err == nil {
		fmt.Printf("Database already exists at %s. Skipping build...\n", dbPath)
		return nil
	}

	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		return fmt.Errorf("failed to open database: %w", err)
	}
	defer db.Close()

	// Pragmas tuned for write-once bulk insert - no crash recovery needed
	for _, pragma := range []string{
		"PRAGMA journal_mode = OFF",
		"PRAGMA synchronous = OFF",
		"PRAGMA locking_mode = EXCLUSIVE",
		"PRAGMA cache_size = -524288",
		tempStorePragma(),
	} {
		if _, err := db.Exec(pragma); err != nil {
			return fmt.Errorf("failed to apply pragma %q: %w", pragma, err)
		}
	}

	// Create table without indices first - building indices after all data is
	//   inserted is much faster than maintaining them row-by-row
	if _, err := db.Exec(model.CreateTableSQL); err != nil {
		return fmt.Errorf("failed to create table: %w", err)
	}

	reader := csv.NewReader(f)
	_, _ = reader.Read() // skip header

	count, err := bulkInsert(db, reader, batchSize)
	if err != nil {
		return err
	}
	fmt.Printf("Inserted %d compounds in %.1f minutes\n", count, time.Since(start).Minutes())
	var names, cas, hmdb, chebi int
	if err := db.QueryRow("SELECT (SELECT COUNT(*) FROM names), (SELECT COUNT(*) FROM cas), (SELECT COUNT(*) FROM hmdb), (SELECT COUNT(*) FROM chebi)").Scan(&names, &cas, &hmdb, &chebi); err != nil {
		return fmt.Errorf("failed to count names: %w", err)
	}
	fmt.Printf("Inserted %d names, %d CAS IDs, %d HMDB IDs and %d ChEBI IDs\n", names, cas, hmdb, chebi)

	fmt.Println("Building indices...")
	indexStart := time.Now()
	if _, err := db.Exec(model.CreateIndexSQL); err != nil {
		return fmt.Errorf("failed to create indices: %w", err)
	}
	fmt.Printf("Indices built in %.1f minutes\n", time.Since(indexStart).Minutes())

	fmt.Printf("Done. Database written to %s (total %.1f minutes)\n", dbPath, time.Since(start).Minutes())
	return nil
}

// tempStorePragma keeps SQLite's temporary data (chiefly the sorter behind
// CREATE INDEX over ~13M rows) in memory, unless SQLITE_TMPDIR is set: then
// it spills to files in that directory. CI sets it, because the in-memory
// sort pushes a memory-capped build agent to its limit; SQLite itself reads
// SQLITE_TMPDIR to place the files.
func tempStorePragma() string {
	if os.Getenv("SQLITE_TMPDIR") != "" {
		return "PRAGMA temp_store = FILE"
	}
	return "PRAGMA temp_store = MEMORY"
}

// bulkInsert inserts all CSV rows using batched transactions for performance
func bulkInsert(db *sql.DB, reader *csv.Reader, batchSize int) (int, error) {
	tx, stmts, err := beginBatch(db)
	if err != nil {
		return 0, err
	}

	count := 0
	for {
		line, err := reader.Read()
		if err == io.EOF {
			break
		}

		if err != nil {
			tx.Rollback()
			return 0, fmt.Errorf("failed to read CSV row: %w", err)
		}

		if len(line) != 13 {
			tx.Rollback()
			return 0, fmt.Errorf("row %d has %d fields, expected 13", count+1, len(line))
		}

		// Skip lines without inchikeys
		if line[7] == "" {
			continue
		}

		// Skip rows with a missing formula or non-numeric fields
		if !hasValidNumericFields(line) {
			log.Printf("skipping row %d (identifier %s): missing or non-numeric fields", count+1, line[0])
			continue
		}

		if _, err := stmts.compound.Exec(
			line[0],      // identifier
			line[7],      // inchikey
			line[7][:14], // first_block
			line[6],      // inchi
			line[5],      // smiles
			line[9],      // compound_name
			line[4],      // molecular_formula
			line[8],      // exact_mass
			line[1],      // literature_count
			line[2],      // patent_count
			line[3],      // annotation_type_count
		); err != nil {
			tx.Rollback()
			return 0, fmt.Errorf("failed to insert row %d: %w", count+1, err)
		}

		if err := insertNames(stmts, line[0], line[9], line[10]); err != nil {
			tx.Rollback()
			return 0, fmt.Errorf("failed to insert names for row %d: %w", count+1, err)
		}

		if err := insertHMDB(stmts, line[0], line[11]); err != nil {
			tx.Rollback()
			return 0, fmt.Errorf("failed to insert HMDB IDs for row %d: %w", count+1, err)
		}

		if err := insertChEBI(stmts, line[0], line[12]); err != nil {
			tx.Rollback()
			return 0, fmt.Errorf("failed to insert ChEBI IDs for row %d: %w", count+1, err)
		}

		count++

		if count%batchSize == 0 {
			stmts.close()
			if err := tx.Commit(); err != nil {
				return 0, fmt.Errorf("failed to commit batch at row %d: %w", count, err)
			}
			if count%(batchSize*10) == 0 {
				fmt.Printf("  %d rows inserted...\n", count)
			}
			tx, stmts, err = beginBatch(db)
			if err != nil {
				return 0, err
			}
		}
	}

	stmts.close()
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("failed to commit final batch: %w", err)
	}

	return count, nil
}

// hasValidNumericFields checks that molecular_formula is present and that
// exact_mass, literature_count, patent_count, and annotation_type_count all
// parse as numbers
func hasValidNumericFields(line []string) bool {
	if line[4] == "" { // molecular_formula
		return false
	}
	for _, idx := range []int{8, 1, 2, 3} { // exact_mass, literature_count, patent_count, annotation_type_count
		if _, err := strconv.ParseFloat(line[idx], 64); err != nil {
			return false
		}
	}
	return true
}

// batchStmts are the inserts prepared in one batch transaction
type batchStmts struct {
	compound, name, cas, hmdb, chebi *sql.Stmt
}

func (b *batchStmts) close() {
	b.compound.Close()
	b.name.Close()
	b.cas.Close()
	b.hmdb.Close()
	b.chebi.Close()
}

func beginBatch(db *sql.DB) (*sql.Tx, *batchStmts, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to begin transaction: %w", err)
	}
	var stmts batchStmts
	for _, s := range []struct {
		dest  **sql.Stmt
		query string
	}{
		{&stmts.compound, model.InsertSQL},
		{&stmts.name, model.InsertNameSQL},
		{&stmts.cas, model.InsertCASSQL},
		{&stmts.hmdb, model.InsertHMDBSQL},
		{&stmts.chebi, model.InsertChEBISQL},
	} {
		stmt, err := tx.Prepare(s.query)
		if err != nil {
			tx.Rollback()
			return nil, nil, fmt.Errorf("failed to prepare insert: %w", err)
		}
		*s.dest = stmt
	}
	return tx, &stmts, nil
}

// insertNames writes the compound's filtered names and CAS IDs
func insertNames(stmts *batchStmts, identifier, title, synonymField string) error {
	names, cas := synonyms.Filter(title, synonymField)
	for _, n := range names {
		if _, err := stmts.name.Exec(n.Key, identifier, n.Rank); err != nil {
			return err
		}
	}
	// Filter keeps PubChem's synonym order, so the position is the CAS rank
	for rank, c := range cas {
		if _, err := stmts.cas.Exec(c, identifier, rank); err != nil {
			return err
		}
	}
	return nil
}

// insertHMDB writes the compound's HMDB IDs from the dataset's HMDB column
func insertHMDB(stmts *batchStmts, identifier, hmdbField string) error {
	for _, id := range synonyms.SplitHMDB(hmdbField) {
		if _, err := stmts.hmdb.Exec(id, identifier); err != nil {
			return err
		}
	}
	return nil
}

// insertChEBI writes the compound's ChEBI IDs from the dataset's ChEBI column
func insertChEBI(stmts *batchStmts, identifier, chebiField string) error {
	for _, n := range synonyms.SplitChEBI(chebiField) {
		if _, err := stmts.chebi.Exec(n, identifier); err != nil {
			return err
		}
	}
	return nil
}
