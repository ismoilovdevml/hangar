package api

import (
	_ "embed"
	"strings"
)

// spdxIDsText is the SPDX license list (licenses and exceptions, version
// 3.29.0, CC0-1.0) as CycloneDX 1.6's spdx.schema.json enumerates it: the
// identifiers a CycloneDX document may give as a license id.
//
//go:embed spdx_ids.txt
var spdxIDsText string

// spdxIDs maps each identifier, lowercased, to its exact spelling.
var spdxIDs = func() map[string]string {
	m := map[string]string{}
	for _, id := range strings.Fields(spdxIDsText) {
		m[strings.ToLower(id)] = id
	}
	return m
}()

// spdxID returns the SPDX identifier s names (case ignored: the Hub writes
// "apache-2.0"), or "" when s is not one.
func spdxID(s string) string { return spdxIDs[strings.ToLower(s)] }
