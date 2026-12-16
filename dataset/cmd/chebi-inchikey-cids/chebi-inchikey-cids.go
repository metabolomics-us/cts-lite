// Writes the ChEBI IDs PubChem has no substance for, matched to a CID by ChEBI's own InChIKey.
// Run by hand once in a while, the output is committed so dataset builds never reach ChEBI

// Usage:
//   go run chebi-inchikey-cids.go <compounds.db> <output.tsv>

package main

import (
	"compress/gzip"
	"database/sql"
	"encoding/csv"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// One row per ChEBI compound with a structure, primary IDs only
const structuresURL = "https://ftp.ebi.ac.uk/pub/databases/chebi/flat_files/structures.tsv.gz"

const sdqURL = "https://pubchem.ncbi.nlm.nih.gov/sdq/sphinxql.cgi"

// Every ChEBI substance in PubChem, with or without a CID
const sdqQuery = `{"download":"sid,cid,sidextid","collection":"substance","where":{"ands":[{"sidsrcname":"ChEBI"}]},"order":["sid,asc"],"start":1,"limit":10000000}`

// The CID a query by InChIKey returns first, ordered like orderByScore in model/model.go.
// A raw query keeps this working on a database built before the chebi table
const topCIDByInChIKey = `SELECT identifier FROM compounds WHERE inchikey = ?
	ORDER BY (0.7 * literature_count + 0.3 * patent_count) DESC LIMIT 1`

// The EBI server drops some connections outright, so each download gets a few tries
const downloadAttempts = 5

func main() {
	if len(os.Args) != 3 {
		log.Fatalf("Usage: chebi-inchikey-cids <compounds.db> <output.tsv>")
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		log.Fatalf("chebi-inchikey-cids failed: %v", err)
	}
}

func run(dbPath, outPath string) error {
	start := time.Now()
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		return fmt.Errorf("failed to open database: %w", err)
	}
	defer db.Close()
	topCID, err := db.Prepare(topCIDByInChIKey)
	if err != nil {
		return fmt.Errorf("failed to prepare InChIKey lookup: %w", err)
	}
	defer topCID.Close()

	fmt.Println("Downloading ChEBI substances from PubChem...")
	inPubChem, err := fetchPubChemChEBI()
	if err != nil {
		return err
	}
	fmt.Printf("PubChem has %d ChEBI IDs\n", len(inPubChem))

	fmt.Println("Downloading ChEBI structures...")
	keys, err := fetchStructures()
	if err != nil {
		return err
	}
	fmt.Printf("ChEBI has %d IDs with an InChIKey\n", len(keys))

	out, err := os.Create(outPath)
	if err != nil {
		return fmt.Errorf("failed to create output: %w", err)
	}
	defer out.Close()
	w := csv.NewWriter(out)
	w.Comma = '\t'
	if err := w.Write([]string{"chebi_id", "cid", "inchikey"}); err != nil {
		return err
	}

	ids := make([]int, 0, len(keys))
	for n := range keys {
		ids = append(ids, n)
	}
	slices.Sort(ids)
	missing, written := 0, 0
	for _, n := range ids {
		// PubChem's own answer wins, a substance without a CID included
		if inPubChem[n] {
			continue
		}
		missing++
		// Tautomers and zwitterions can share an InChIKey, so only the top CID by score is kept
		var cid string
		err := topCID.QueryRow(keys[n]).Scan(&cid)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return fmt.Errorf("InChIKey lookup failed: %w", err)
		}
		if err := w.Write([]string{strconv.Itoa(n), cid, keys[n]}); err != nil {
			return err
		}
		written++
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	fmt.Printf("%d ChEBI IDs are not in PubChem, %d of them match a CID. Written to %s in %.1f seconds\n",
		missing, written, outPath, time.Since(start).Seconds())
	return nil
}

// fetchPubChemChEBI returns every ChEBI number PubChem has a substance for
func fetchPubChemChEBI() (map[int]bool, error) {
	params := url.Values{"infmt": {"json"}, "outfmt": {"csv"}, "query": {sdqQuery}}
	body, err := download(sdqURL + "?" + params.Encode())
	if err != nil {
		return nil, err
	}
	defer body.Close()

	reader := csv.NewReader(body)
	header, err := reader.Read()
	if err != nil {
		return nil, err
	}
	idCol := slices.Index(header, "sidextid")
	if idCol < 0 {
		return nil, fmt.Errorf("unexpected SDQ response, starting %q", strings.Join(header, ","))
	}
	ids := map[int]bool{}
	for {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if n, err := strconv.Atoi(strings.TrimPrefix(row[idCol], "CHEBI:")); err == nil {
			ids[n] = true
		}
	}
	// An empty set would write every ChEBI ID as missing from PubChem
	if len(ids) == 0 {
		return nil, fmt.Errorf("no ChEBI substances returned, has the source name changed?")
	}
	return ids, nil
}

// fetchStructures returns the standard InChIKey of each ChEBI number with a structure
func fetchStructures() (map[int]string, error) {
	body, err := download(structuresURL)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	gz, err := gzip.NewReader(body)
	if err != nil {
		return nil, err
	}

	// Molfiles are quoted and span several lines, which encoding/csv reads as one field
	reader := csv.NewReader(gz)
	reader.Comma = '\t'
	reader.LazyQuotes = true
	header, err := reader.Read()
	if err != nil {
		return nil, err
	}
	idCol, keyCol := slices.Index(header, "compound_id"), slices.Index(header, "standard_inchi_key")
	if idCol < 0 || keyCol < 0 {
		return nil, fmt.Errorf("unexpected structures header %q", strings.Join(header, ","))
	}
	keys := map[int]string{}
	for {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		n, err := strconv.Atoi(row[idCol])
		if err != nil || row[keyCol] == "" {
			continue
		}
		keys[n] = row[keyCol]
	}
	return keys, nil
}

// download opens a URL, retrying connection failures
func download(u string) (io.ReadCloser, error) {
	var lastErr error
	for attempt := 1; attempt <= downloadAttempts; attempt++ {
		resp, err := http.Get(u)
		if err == nil && resp.StatusCode == http.StatusOK {
			return resp.Body, nil
		}
		if err == nil {
			resp.Body.Close()
			err = fmt.Errorf("%s", resp.Status)
		}
		lastErr = err
		time.Sleep(time.Duration(attempt) * time.Second)
	}
	return nil, fmt.Errorf("failed to download %s: %w", u, lastErr)
}
