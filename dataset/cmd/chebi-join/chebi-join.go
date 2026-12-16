// Adds a ChEBI column to a CTS-Lite CSV dataset

// Usage:
//   go run chebi-join.go <input.csv> <chebi_inchikey_cids.tsv> <output.csv>

package main

import (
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
)

const sdqURL = "https://pubchem.ncbi.nlm.nih.gov/sdq/sphinxql.cgi"

// The source name ChEBI deposits under
const chebiSource = "ChEBI"

// Every ChEBI substance with its CID and ChEBI ID
const sdqQuery = `{"download":"sid,cid,sidextid","collection":"substance","where":{"ands":[{"sidsrcname":"` +
	chebiSource + `"}]},"order":["sid,asc"],"start":1,"limit":10000000}`

// Columns a dataset has before the ChEBI column is added
const inputColumns = 12

func main() {
	if len(os.Args) != 4 {
		log.Fatalf("Usage: chebi-join <input.csv> <chebi_inchikey_cids.tsv> <output.csv>")
	}
	if err := run(os.Args[1], os.Args[2], os.Args[3]); err != nil {
		log.Fatalf("chebi-join failed: %v", err)
	}
}

func run(inPath, staticPath, outPath string) error {
	start := time.Now()

	in, err := os.Open(inPath)
	if err != nil {
		return fmt.Errorf("failed to open CSV: %w", err)
	}
	defer in.Close()

	// Checked before the download so a wrong file fails in seconds instead of minutes
	reader := csv.NewReader(in)
	header, err := reader.Read()
	if err != nil {
		return fmt.Errorf("failed to read CSV header: %w", err)
	}
	if len(header) != inputColumns {
		return fmt.Errorf("%s has %d columns, expected %d (does it already have a ChEBI column?)", inPath, len(header), inputColumns)
	}

	static, err := os.Open(staticPath)
	if err != nil {
		return fmt.Errorf("failed to open %s: %w", staticPath, err)
	}
	defer static.Close()
	extra, err := parseStatic(static)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", staticPath, err)
	}

	fmt.Println("Downloading ChEBI substances from PubChem...")
	ids, inPubChem, err := fetchChEBI(sdqURL)
	if err != nil {
		return err
	}
	added := mergeStatic(ids, inPubChem, extra)
	fmt.Printf("Found ChEBI IDs for %d CIDs, %d IDs from %s, in %.1f seconds\n", len(ids), added, staticPath, time.Since(start).Seconds())

	out, err := os.Create(outPath)
	if err != nil {
		return fmt.Errorf("failed to create output CSV: %w", err)
	}
	defer out.Close()

	rows, withIDs, err := joinChEBI(reader, header, csv.NewWriter(out), ids)
	if err != nil {
		return err
	}
	fmt.Printf("%d of %d compounds have a ChEBI ID. Written to %s (total %.1f minutes)\n", withIDs, rows, outPath, time.Since(start).Minutes())
	return nil
}

// fetchChEBI downloads ChEBI's substances from SDQ and returns the ChEBI numbers per CID,
// plus every ChEBI number PubChem has a substance for, with a CID or not
func fetchChEBI(endpoint string) (map[string][]int, map[int]bool, error) {
	params := url.Values{"infmt": {"json"}, "outfmt": {"csv"}, "query": {sdqQuery}}
	resp, err := http.Get(endpoint + "?" + params.Encode())
	if err != nil {
		return nil, nil, fmt.Errorf("failed to download ChEBI substances: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("failed to download ChEBI substances: %s", resp.Status)
	}

	ids, inPubChem, err := parseSDQ(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read ChEBI substances: %w", err)
	}
	// An empty column would build fine and quietly lose every ChEBI lookup
	if len(ids) == 0 {
		return nil, nil, fmt.Errorf("no %q substances returned, has the source name changed?", chebiSource)
	}
	return ids, inPubChem, nil
}

// parseSDQ returns the ChEBI numbers per CID from SDQ's sid,cid,sidextid CSV, and every
// ChEBI number seen. A substance without a CID is one PubChem could not map, so it adds none
func parseSDQ(r io.Reader) (map[string][]int, map[int]bool, error) {
	reader := csv.NewReader(r)
	header, err := reader.Read()
	if err != nil {
		return nil, nil, err
	}
	cidCol, idCol := slices.Index(header, "cid"), slices.Index(header, "sidextid")
	if cidCol < 0 || idCol < 0 {
		return nil, nil, fmt.Errorf("unexpected response, starting %q", strings.Join(header, ","))
	}

	ids := map[string][]int{}
	inPubChem := map[int]bool{}
	for {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		n, err := strconv.Atoi(strings.TrimPrefix(row[idCol], "CHEBI:"))
		if err != nil {
			continue
		}
		inPubChem[n] = true
		cid := row[cidCol]
		if cid == "" || slices.Contains(ids[cid], n) {
			continue
		}
		ids[cid] = append(ids[cid], n)
	}
	return ids, inPubChem, nil
}

// parseStatic reads the chebi_id, cid, inchikey TSV written by chebi-inchikey-cids
func parseStatic(r io.Reader) (map[int]string, error) {
	reader := csv.NewReader(r)
	reader.Comma = '\t'
	header, err := reader.Read()
	if err != nil {
		return nil, err
	}
	idCol, cidCol := slices.Index(header, "chebi_id"), slices.Index(header, "cid")
	if idCol < 0 || cidCol < 0 {
		return nil, fmt.Errorf("unexpected header %q", strings.Join(header, "\t"))
	}
	cids := map[int]string{}
	for {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		n, err := strconv.Atoi(row[idCol])
		if err != nil {
			return nil, fmt.Errorf("bad ChEBI number %q", row[idCol])
		}
		cids[n] = row[cidCol]
	}
	return cids, nil
}

// mergeStatic adds the InChIKey matches PubChem still has no substance for and sorts each
// CID's ChEBI numbers. PubChem's own mapping wins once it has the ID, CID or not
func mergeStatic(ids map[string][]int, inPubChem map[int]bool, extra map[int]string) (added int) {
	for n, cid := range extra {
		if inPubChem[n] || slices.Contains(ids[cid], n) {
			continue
		}
		ids[cid] = append(ids[cid], n)
		added++
	}
	for _, list := range ids {
		slices.Sort(list)
	}
	return added
}

// joinChEBI copies the dataset with each CID's ChEBI IDs appended, "|" separated like Synonyms
func joinChEBI(reader *csv.Reader, header []string, writer *csv.Writer, ids map[string][]int) (rows, withIDs int, err error) {
	if err := writer.Write(append(header, "ChEBI")); err != nil {
		return 0, 0, fmt.Errorf("failed to write CSV header: %w", err)
	}
	for {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return rows, withIDs, fmt.Errorf("failed to read CSV row %d: %w", rows+1, err)
		}
		list := ids[row[0]]
		parts := make([]string, len(list))
		for i, n := range list {
			parts[i] = "CHEBI:" + strconv.Itoa(n)
		}
		if len(parts) > 0 {
			withIDs++
		}
		if err := writer.Write(append(row, strings.Join(parts, "|"))); err != nil {
			return rows, withIDs, fmt.Errorf("failed to write CSV row %d: %w", rows+1, err)
		}
		rows++
	}
	writer.Flush()
	return rows, withIDs, writer.Error()
}
