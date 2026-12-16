package model

import (
	"database/sql"
	"fmt"
	"runtime"
	"strconv"
	"strings"

	"ctslite/synonyms"

	_ "modernc.org/sqlite" // SQLite driver
)

type ClassyFireInfo struct {
	Error        string `json:"error,omitempty"`
	Kingdom      string `json:"kingdom,omitempty"`
	Superclass   string `json:"superclass,omitempty"`
	Class        string `json:"class,omitempty"`
	Subclass     string `json:"subclass,omitempty"`
	DirectParent string `json:"direct_parent,omitempty"`
	Description  string `json:"description,omitempty"`
}

type Compound struct {
	Identifier          string          `json:"identifier"`
	InChIKey            string          `json:"inchikey"`
	InChI               string          `json:"inchi"`
	Smiles              string          `json:"smiles"`
	CompoundName        string          `json:"compound_name"`
	MolecularFormula    string          `json:"molecular_formula"`
	ExactMass           float64         `json:"exact_mass"`
	LiteratureCount     float32         `json:"literature_count"`
	PatentCount         float32         `json:"patent_count"`
	AnnotationTypeCount float32         `json:"annotation_type_count"`
	CASIDs     []string        `json:"cas_ids,omitempty"`
	HMDBIDs    []string        `json:"hmdb_ids,omitempty"`
	ChEBIIDs   []string        `json:"chebi_ids,omitempty"`
	ClassyFire *ClassyFireInfo `json:"classyfire,omitempty"`
}

type SingleResult struct {
	Query           string      `json:"query"`
	QueryType       string      `json:"query_type"`
	ConvertedQuery  string      `json:"converted_query,omitempty"`
	MatchFound      bool        `json:"found_match"`
	MatchLevel      string      `json:"match_level"`
	Matches         []*Compound `json:"matches"`
	ErrMsg          string      `json:"error_message"`
	Pending         bool        `json:"pending,omitempty"` // true while the fallback request is in flight
	DerivedInChIKey string      `json:"-"`
	Rejected        bool        `json:"-"` // a forced query type ruled the query out, so the fallback skips it
}

// PubChemIndex wraps an SQLite database and prepared statements for each lookup type
type PubChemIndex struct {
	db            *sql.DB
	byPubChemID   *sql.Stmt
	byPubChemID1  *sql.Stmt
	byInChIKey    *sql.Stmt
	byInChIKey1   *sql.Stmt
	byFirstBlock  *sql.Stmt
	byFirstBlock1 *sql.Stmt
	byInChI       *sql.Stmt
	byInChI1      *sql.Stmt
	bySmiles      *sql.Stmt
	bySmiles1     *sql.Stmt
	byFormula     *sql.Stmt
	byFormula1    *sql.Stmt
	byName        *sql.Stmt
	byName1       *sql.Stmt
	byCAS         *sql.Stmt
	byCAS1        *sql.Stmt
	byHMDB        *sql.Stmt
	byHMDB1       *sql.Stmt
	byChEBI       *sql.Stmt
	byChEBI1      *sql.Stmt
}

const compoundCols = `identifier, inchikey, inchi, smiles, compound_name,
	molecular_formula, exact_mass, literature_count, patent_count, annotation_type_count`
const selectCols = `SELECT ` + compoundCols + ` FROM compounds`
const score = `(0.7 * literature_count + 0.3 * patent_count)`
const orderByScore = ` ORDER BY ` + score + ` DESC`

// USING lets the shared column list name identifier without saying which table it comes from
const selectByName = `SELECT ` + compoundCols + ` FROM names JOIN compounds USING (identifier) WHERE name_norm = ?`
const selectByCAS = `SELECT ` + compoundCols + ` FROM cas JOIN compounds USING (identifier) WHERE cas = ?`
const selectByHMDB = `SELECT ` + compoundCols + ` FROM hmdb JOIN compounds USING (identifier) WHERE hmdb_id = ?`
const selectByChEBI = `SELECT ` + compoundCols + ` FROM chebi JOIN compounds USING (identifier) WHERE chebi_id = ?`

// A name ranks by how prominent it is for each compound (0 is the title), then by score
const orderByNameRank = ` ORDER BY rank, ` + score + ` DESC`

// OpenSQLiteIndex opens a pre-built SQLite database for production use
func OpenSQLiteIndex(dbPath string) (*PubChemIndex, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	// Performance tuning: mmap lets the OS page cache serve reads directly from
	//   the mapped file, reducing Go heap and GC pressure
	pragmas := []string{
		"PRAGMA mmap_size = 2147483648", // 2 GB memory-mapped I/O (adjusted for ECS instance resources)
		"PRAGMA cache_size = -131072",   // 128 MB SQLite page cache
		"PRAGMA temp_store = MEMORY",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			db.Close()
			return nil, fmt.Errorf("failed to apply pragma %q: %w", p, err)
		}
	}

	// WAL mode allows multiple concurrent readers; it was set at build time and
	//   is persisted in the DB file, so we don't need to set it again here
	db.SetMaxOpenConns(runtime.NumCPU() * 2)
	db.SetMaxIdleConns(runtime.NumCPU())

	return newIndex(db)
}

// newIndex prepares all statements on an already-configured *sql.DB
func newIndex(db *sql.DB) (*PubChemIndex, error) {
	idx := &PubChemIndex{db: db}

	stmts := []struct {
		dest  **sql.Stmt
		query string
	}{
		{&idx.byPubChemID, selectCols + ` WHERE identifier = ?` + orderByScore},
		{&idx.byPubChemID1, selectCols + ` WHERE identifier = ?` + orderByScore + ` LIMIT 1`},
		{&idx.byInChIKey, selectCols + ` WHERE inchikey = ?` + orderByScore},
		{&idx.byInChIKey1, selectCols + ` WHERE inchikey = ?` + orderByScore + ` LIMIT 1`},
		{&idx.byFirstBlock, selectCols + ` WHERE first_block = ?` + orderByScore},
		{&idx.byFirstBlock1, selectCols + ` WHERE first_block = ?` + orderByScore + ` LIMIT 1`},
		{&idx.byInChI, selectCols + ` WHERE inchi = ?` + orderByScore},
		{&idx.byInChI1, selectCols + ` WHERE inchi = ?` + orderByScore + ` LIMIT 1`},
		{&idx.bySmiles, selectCols + ` WHERE smiles = ?` + orderByScore},
		{&idx.bySmiles1, selectCols + ` WHERE smiles = ?` + orderByScore + ` LIMIT 1`},
		{&idx.byFormula, selectCols + ` WHERE molecular_formula = ?` + orderByScore},
		{&idx.byFormula1, selectCols + ` WHERE molecular_formula = ?` + orderByScore + ` LIMIT 1`},
		{&idx.byName, selectByName + orderByNameRank},
		{&idx.byName1, selectByName + orderByNameRank + ` LIMIT 1`},
		{&idx.byCAS, selectByCAS + orderByScore},
		{&idx.byCAS1, selectByCAS + orderByScore + ` LIMIT 1`},
		{&idx.byHMDB, selectByHMDB + orderByScore},
		{&idx.byHMDB1, selectByHMDB + orderByScore + ` LIMIT 1`},
		{&idx.byChEBI, selectByChEBI + orderByScore},
		{&idx.byChEBI1, selectByChEBI + orderByScore + ` LIMIT 1`},
	}

	for _, s := range stmts {
		stmt, err := db.Prepare(s.query)
		if err != nil {
			db.Close()
			return nil, fmt.Errorf("failed to prepare statement: %w", err)
		}
		*s.dest = stmt
	}

	return idx, nil
}

// CreateTableSQL and CreateIndexSQL are exported so cmd/build-db can reuse them
const CreateTableSQL = `CREATE TABLE IF NOT EXISTS compounds (
	identifier        TEXT NOT NULL,
	inchikey          TEXT NOT NULL,
	first_block       TEXT NOT NULL,
	inchi             TEXT NOT NULL,
	smiles            TEXT NOT NULL,
	compound_name     TEXT NOT NULL,
	molecular_formula TEXT NOT NULL,
	exact_mass		  REAL NOT NULL,
	literature_count  REAL NOT NULL,
	patent_count      REAL NOT NULL,
	annotation_type_count REAL NOT NULL
);
CREATE TABLE IF NOT EXISTS names (
	name_norm  TEXT NOT NULL,
	identifier TEXT NOT NULL,
	rank       INTEGER NOT NULL,
	PRIMARY KEY (name_norm, identifier)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS cas (
	cas        TEXT NOT NULL,
	identifier TEXT NOT NULL,
	rank       INTEGER NOT NULL,
	PRIMARY KEY (cas, identifier)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS hmdb (
	hmdb_id    TEXT NOT NULL,
	identifier TEXT NOT NULL,
	PRIMARY KEY (hmdb_id, identifier)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS chebi (
	chebi_id   INTEGER NOT NULL,
	identifier TEXT NOT NULL,
	PRIMARY KEY (chebi_id, identifier)
) WITHOUT ROWID`

const CreateIndexSQL = `
CREATE INDEX IF NOT EXISTS idx_pubchem_id  ON compounds(identifier);
CREATE INDEX IF NOT EXISTS idx_inchikey    ON compounds(inchikey);
CREATE INDEX IF NOT EXISTS idx_first_block ON compounds(first_block);
CREATE INDEX IF NOT EXISTS idx_inchi       ON compounds(inchi);
CREATE INDEX IF NOT EXISTS idx_smiles      ON compounds(smiles);
CREATE INDEX IF NOT EXISTS idx_formula     ON compounds(molecular_formula);
CREATE INDEX IF NOT EXISTS idx_cas_identifier  ON cas(identifier, rank);
CREATE INDEX IF NOT EXISTS idx_hmdb_identifier ON hmdb(identifier);
CREATE INDEX IF NOT EXISTS idx_chebi_identifier ON chebi(identifier)`

const InsertSQL = `INSERT INTO compounds
	(identifier, inchikey, first_block, inchi, smiles, compound_name, molecular_formula, exact_mass, literature_count, patent_count, annotation_type_count)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

// The names, cas, hmdb and chebi tables are keyed on their lookup value
const InsertNameSQL = `INSERT OR IGNORE INTO names (name_norm, identifier, rank) VALUES (?, ?, ?)`

// A CAS ID's rank is its position among the compound's CAS IDs in PubChem's synonym order
const InsertCASSQL = `INSERT OR IGNORE INTO cas (cas, identifier, rank) VALUES (?, ?, ?)`

const InsertHMDBSQL = `INSERT OR IGNORE INTO hmdb (hmdb_id, identifier) VALUES (?, ?)`

// A ChEBI ID is stored as its number, so a compound's IDs sort numerically
const InsertChEBISQL = `INSERT OR IGNORE INTO chebi (chebi_id, identifier) VALUES (?, ?)`

// query executes a prepared statement and scans all result rows into Compound pointers
func (idx *PubChemIndex) query(stmt *sql.Stmt, arg any) ([]*Compound, error) {
	rows, err := stmt.Query(arg)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}
	defer rows.Close()

	var compounds []*Compound
	for rows.Next() {
		c := &Compound{}
		// Read exact mass, literature count, patent count, and annotation type count as strings in case of null/empty strings
		var exactMass, litCount, patCount, annotCount sql.NullString
		if err := rows.Scan(
			&c.Identifier, &c.InChIKey, &c.InChI, &c.Smiles, &c.CompoundName,
			&c.MolecularFormula, &exactMass, &litCount, &patCount, &annotCount,
		); err != nil {
			return nil, fmt.Errorf("scan failed: %w", err)
		}
		c.ExactMass, _ = strconv.ParseFloat(exactMass.String, 64)
		lc, _ := strconv.ParseFloat(litCount.String, 32)
		c.LiteratureCount = float32(lc)
		pc, _ := strconv.ParseFloat(patCount.String, 32)
		c.PatentCount = float32(pc)
		ac, _ := strconv.ParseFloat(annotCount.String, 32)
		c.AnnotationTypeCount = float32(ac)
		compounds = append(compounds, c)
	}
	return compounds, rows.Err()
}

func (idx *PubChemIndex) QueryByPubChemID(id string, topHitOnly bool) ([]*Compound, error) {
	if topHitOnly {
		return idx.query(idx.byPubChemID1, id)
	}
	return idx.query(idx.byPubChemID, id)
}

func (idx *PubChemIndex) QueryByInChIKey(key string, topHitOnly bool) ([]*Compound, error) {
	if topHitOnly {
		return idx.query(idx.byInChIKey1, key)
	}
	return idx.query(idx.byInChIKey, key)
}

func (idx *PubChemIndex) QueryByFirstBlock(block string, topHitOnly bool) ([]*Compound, error) {
	if topHitOnly {
		return idx.query(idx.byFirstBlock1, block)
	}
	return idx.query(idx.byFirstBlock, block)
}

func (idx *PubChemIndex) QueryByInChI(inchi string, topHitOnly bool) ([]*Compound, error) {
	if topHitOnly {
		return idx.query(idx.byInChI1, inchi)
	}
	return idx.query(idx.byInChI, inchi)
}

func (idx *PubChemIndex) QueryBySmiles(smiles string, topHitOnly bool) ([]*Compound, error) {
	if topHitOnly {
		return idx.query(idx.bySmiles1, smiles)
	}
	return idx.query(idx.bySmiles, smiles)
}

func (idx *PubChemIndex) QueryByFormula(formula string, topHitOnly bool) ([]*Compound, error) {
	if topHitOnly {
		return idx.query(idx.byFormula1, formula)
	}
	return idx.query(idx.byFormula, formula)
}

// QueryByName normalizes the name the same way build-db stored it, so callers pass it as typed
func (idx *PubChemIndex) QueryByName(name string, topHitOnly bool) ([]*Compound, error) {
	compounds, _, err := idx.QueryByNameKey(name, topHitOnly)
	return compounds, err
}

// QueryByNameKey is QueryByName that also returns the key that matched, which differs
// from the normalized name when one of its variants did
func (idx *PubChemIndex) QueryByNameKey(name string, topHitOnly bool) ([]*Compound, string, error) {
	key := synonyms.Normalize(name)
	stmt := idx.byName
	if topHitOnly {
		stmt = idx.byName1
	}
	// Rewrites of lab spellings are tried only once the name itself misses
	var compounds []*Compound
	for _, k := range append([]string{key}, synonyms.Variants(key)...) {
		var err error
		compounds, err = idx.query(stmt, k)
		if err != nil {
			return nil, "", err
		}
		if len(compounds) > 0 {
			return compounds, k, nil
		}
	}
	return compounds, "", nil
}

func (idx *PubChemIndex) QueryByCAS(cas string, topHitOnly bool) ([]*Compound, error) {
	if topHitOnly {
		return idx.query(idx.byCAS1, cas)
	}
	return idx.query(idx.byCAS, cas)
}

// QueryByHMDB takes the 7-digit form stored in the hmdb table, see synonyms.NormalizeHMDB
func (idx *PubChemIndex) QueryByHMDB(id string, topHitOnly bool) ([]*Compound, error) {
	if topHitOnly {
		return idx.query(idx.byHMDB1, id)
	}
	return idx.query(idx.byHMDB, id)
}

// QueryByChEBI takes the number of a ChEBI ID, see synonyms.ChEBINumber
func (idx *PubChemIndex) QueryByChEBI(n int, topHitOnly bool) ([]*Compound, error) {
	if topHitOnly {
		return idx.query(idx.byChEBI1, n)
	}
	return idx.query(idx.byChEBI, n)
}

// externalIDChunk keeps each IN list well under SQLite's bound parameter limit
const externalIDChunk = 500

// AttachExternalIDs sets CASIDs, HMDBIDs and ChEBIIDs on each compound
func (idx *PubChemIndex) AttachExternalIDs(compounds []*Compound) error {
	if len(compounds) == 0 {
		return nil
	}
	byCID := map[string][]*Compound{}
	var cids []string
	for _, c := range compounds {
		c.CASIDs, c.HMDBIDs, c.ChEBIIDs = nil, nil, nil
		if _, seen := byCID[c.Identifier]; !seen {
			cids = append(cids, c.Identifier)
		}
		byCID[c.Identifier] = append(byCID[c.Identifier], c)
	}

	for start := 0; start < len(cids); start += externalIDChunk {
		chunk := cids[start:min(start+externalIDChunk, len(cids))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		in := `(` + strings.Repeat(`?,`, len(chunk)-1) + `?)`
		// Both orders come straight off the reverse indexes, no sort needed
		if err := idx.collectIDs(`SELECT identifier, cas FROM cas WHERE identifier IN `+in+` ORDER BY identifier, rank`,
			args, byCID, func(c *Compound, id string) { c.CASIDs = append(c.CASIDs, id) }); err != nil {
			return err
		}
		if err := idx.collectIDs(`SELECT identifier, hmdb_id FROM hmdb WHERE identifier IN `+in+` ORDER BY identifier, hmdb_id`,
			args, byCID, func(c *Compound, id string) { c.HMDBIDs = append(c.HMDBIDs, id) }); err != nil {
			return err
		}
		// chebi_id is the bare number, written back as CHEBI:<number>
		if err := idx.collectIDs(`SELECT identifier, chebi_id FROM chebi WHERE identifier IN `+in+` ORDER BY identifier, chebi_id`,
			args, byCID, func(c *Compound, id string) { c.ChEBIIDs = append(c.ChEBIIDs, "CHEBI:"+id) }); err != nil {
			return err
		}
	}
	return nil
}

// collectIDs runs one (CID, id) query and hands each row to add() for every compound with that CID
func (idx *PubChemIndex) collectIDs(query string, args []any, byCID map[string][]*Compound, add func(*Compound, string)) error {
	rows, err := idx.db.Query(query, args...)
	if err != nil {
		return fmt.Errorf("external ID query failed: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid, id string
		if err := rows.Scan(&cid, &id); err != nil {
			return fmt.Errorf("external ID scan failed: %w", err)
		}
		for _, c := range byCID[cid] {
			add(c, id)
		}
	}
	return rows.Err()
}

// Close releases the database connection and all prepared statements.
func (idx *PubChemIndex) Close() error {
	return idx.db.Close()
}
