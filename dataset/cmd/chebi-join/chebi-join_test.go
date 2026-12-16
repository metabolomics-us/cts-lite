package main

import (
	"bytes"
	"encoding/csv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestParseSDQAndMergeStatic(t *testing.T) {
	// CHEBI:99999 has no CID, so PubChem knows it but maps it nowhere
	sdq := "sid,cid,sidextid\n1,2519,CHEBI:27732\n2,962,CHEBI:15377\n3,962,CHEBI:1000\n4,,CHEBI:99999\n"
	ids, inPubChem, err := parseSDQ(strings.NewReader(sdq))
	if err != nil {
		t.Fatalf("parseSDQ failed: %v", err)
	}
	if !inPubChem[99999] || len(inPubChem) != 4 {
		t.Errorf("inPubChem = %v, want all 4 IDs", inPubChem)
	}

	extra, err := parseStatic(strings.NewReader("chebi_id\tcid\tinchikey\n500\t2519\tKEY\n99999\t7\tKEY\n"))
	if err != nil {
		t.Fatalf("parseStatic failed: %v", err)
	}
	// 99999 is skipped since PubChem already has it, even without a CID
	if added := mergeStatic(ids, inPubChem, extra); added != 1 {
		t.Errorf("mergeStatic added %d, want 1", added)
	}
	want := map[string][]int{"2519": {500, 27732}, "962": {1000, 15377}}
	if diff := cmp.Diff(want, ids); diff != "" {
		t.Errorf("ids mismatch (-want +got):\n%s", diff)
	}

	if _, _, err := parseSDQ(strings.NewReader("SDQOutputSet ::= {\n")); err == nil {
		t.Error("expected error for a non-CSV response, got nil")
	}
}

func TestJoinChEBI(t *testing.T) {
	reader := csv.NewReader(strings.NewReader("962,a\n7,b\n"))
	var out bytes.Buffer
	rows, withIDs, err := joinChEBI(reader, []string{"Identifier", "Name"}, csv.NewWriter(&out), map[string][]int{"962": {1000, 15377}})
	if err != nil {
		t.Fatalf("joinChEBI failed: %v", err)
	}
	if rows != 2 || withIDs != 1 {
		t.Errorf("got %d rows and %d with IDs, want 2 and 1", rows, withIDs)
	}
	want := "Identifier,Name,ChEBI\n962,a,CHEBI:1000|CHEBI:15377\n7,b,\n"
	if out.String() != want {
		t.Errorf("output mismatch:\ngot  %q\nwant %q", out.String(), want)
	}
}
