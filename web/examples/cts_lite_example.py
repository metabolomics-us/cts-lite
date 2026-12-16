#!/usr/bin/env python3
"""
Example Usage:

    python cts_lite_example.py caffeine 2244 CCO
    python cts_lite_example.py --all-matches --classyfire caffeine
    python cts_lite_example.py --query-type formula CO
"""

import argparse
import json
import urllib.parse
import urllib.request

parser = argparse.ArgumentParser(description="Match chemical identifiers with CTS-Lite")
parser.add_argument("queries", nargs="+", help="names, InChIKeys, InChI, SMILES, formulas, CIDs, CAS, HMDB or ChEBI IDs")
parser.add_argument("--all-matches", action="store_true", help="return every match, not only the top hit")
parser.add_argument("--no-first-block", action="store_true", help="disable InChIKey first block matches")
parser.add_argument("--classyfire", action="store_true", help="add ClassyFire classification")
parser.add_argument("--query-type", help="force a query type: name, smiles, inchikey, inchi, formula, pubchem_id, hmdb, chebi or cas")
parser.add_argument("--url", default="https://cts-lite.metabolomics.us", help="CTS-Lite server")
args = parser.parse_args()

# Request parameters go in the URL, queries in the JSON body
params = {
    "top_hit_only": "false" if args.all_matches else "true",
    "first_block_matches": "false" if args.no_first_block else "true",
    "classyfire": "true" if args.classyfire else "false",
}
if args.query_type:
    params["query_type"] = args.query_type

request = urllib.request.Request(
    args.url + "/match?" + urllib.parse.urlencode(params),
    data=json.dumps({"queries": args.queries}).encode("utf-8"),
    headers={"Content-Type": "application/json"},
)
with urllib.request.urlopen(request) as response:
    results = json.load(response)

# One result per query, in the order sent
for result in results:
    print(f"{result['query']} ({result['query_type']})")
    if not result["found_match"]:
        print(f"  no match: {result['error_message']}")
        continue
    print(f"  {result['match_level']}")
    for compound in result["matches"]:
        print(f"  CID {compound['identifier']}  {compound['inchikey']}  {compound['compound_name']}  {compound['molecular_formula']}")
        if "classyfire" in compound:
            cf = compound["classyfire"]
            print(f"    ClassyFire: {cf.get('superclass')} > {cf.get('class')} > {cf.get('direct_parent')}")
