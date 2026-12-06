package household

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The operator's note is never shown to members, nor returned over MCP or the
// API (ADR-00062). sqlc generates a Household model carrying OperatorNote in
// every *db package, so a member-facing query that selected the note, or every
// column of households, would put it on a row type a member's page, tool or
// response can reach. This test reads the SQL itself, so a query added later
// in any package is checked without anyone listing it here.

// operatorQueries is the only query file allowed to name operator_note.
var operatorQueries = filepath.Join("internal", "household", "queries", "operator.sql")

var (
	sqlComment = regexp.MustCompile(`--[^\n]*`)
	// starSelect is a projection of every column: "SELECT *" or "alias.*".
	starSelect = regexp.MustCompile(`(?i)\bselect\s+\*|\b\w+\.\*`)
	households = regexp.MustCompile(`(?i)\bhouseholds\b`)
)

func TestOperatorNoteIsReadOnlyByTheOperatorQueries(t *testing.T) {
	root := filepath.Join("..", "..")
	var files int
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Ext(path) != ".sql" || filepath.Base(filepath.Dir(path)) != "queries" {
			return nil
		}
		files++
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sql := sqlComment.ReplaceAllString(string(raw), "")
		if rel != operatorQueries && strings.Contains(strings.ToLower(sql), "operator_note") {
			t.Errorf("%s names operator_note; only %s may read it", rel, operatorQueries)
		}
		for _, stmt := range strings.Split(sql, ";") {
			if households.MatchString(stmt) && starSelect.MatchString(stmt) {
				t.Errorf("%s selects every column in a statement over households, which would carry operator_note:\n%s", rel, strings.TrimSpace(stmt))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("found no query files under internal/; the walk is looking in the wrong place")
	}
}
