package docs_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

const maxHeldBackAgeDays = 60

// checkHeldBack parses every Markdown table in content, requires each table to
// carry a "Last reviewed" column, and verifies every row has a valid YYYY-MM-DD
// date within maxDays of now (UTC).
func checkHeldBack(content string, now time.Time, maxDays int) error {
	lines := strings.Split(content, "\n")
	utc := now.UTC()
	today := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)

	var (
		errs              []string
		reviewCol         = -1
		inTable           bool
		inFence           bool
		expectSeparator   bool
		foundReviewTables int
	)

	for i, raw := range lines {
		lineNum := i + 1
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "```") {
			inFence = !inFence
			inTable = false
			reviewCol = -1
			expectSeparator = false
			continue
		}
		if inFence {
			continue
		}
		if !strings.HasPrefix(line, "|") || !strings.HasSuffix(line, "|") {
			inTable = false
			reviewCol = -1
			expectSeparator = false
			continue
		}

		cells := splitMarkdownRow(line)
		if !inTable {
			inTable = true
			reviewCol = -1
			for idx, c := range cells {
				if strings.EqualFold(c, "Last reviewed") {
					reviewCol = idx
					break
				}
			}
			if reviewCol < 0 {
				errs = append(errs, fmt.Sprintf("line %d: table is missing a 'Last reviewed' column", lineNum))
				continue
			}
			foundReviewTables++
			expectSeparator = true
			continue
		}

		if reviewCol < 0 {
			continue
		}
		if expectSeparator {
			expectSeparator = false
			if isSeparatorRow(cells) {
				continue
			}
		}

		if reviewCol >= len(cells) {
			errs = append(errs, fmt.Sprintf("line %d: missing Last reviewed column", lineNum))
			continue
		}
		dateText := cells[reviewCol]
		reviewed, err := time.Parse("2006-01-02", dateText)
		if err != nil {
			errs = append(errs, fmt.Sprintf("line %d: invalid Last reviewed date %q (want YYYY-MM-DD)", lineNum, dateText))
			continue
		}
		ageDays := int(today.Sub(reviewed).Hours() / 24)
		// Allow 1 day of timezone slack (e.g. UTC+2/UTC+14 vs UTC CI runner).
		if ageDays < -1 {
			errs = append(errs, fmt.Sprintf("line %d: Last reviewed date %s is in the future", lineNum, dateText))
			continue
		}
		if ageDays > maxDays {
			item := ""
			if len(cells) > 0 {
				item = cells[0]
			}
			errs = append(errs, fmt.Sprintf("line %d (%s): last reviewed %s (%d days ago, limit is %d days)", lineNum, item, dateText, ageDays, maxDays))
		}
	}

	if foundReviewTables == 0 {
		errs = append(errs, "no table with a 'Last reviewed' column found")
	}
	if len(errs) > 0 {
		return fmt.Errorf("held-back.md review check failed:\n- %s", strings.Join(errs, "\n- "))
	}
	return nil
}

// splitMarkdownRow splits a pipe-delimited Markdown table row while respecting
// escaped pipes (\|) and inline code spans (`a | b`).
func splitMarkdownRow(line string) []string {
	trimmed := strings.TrimPrefix(strings.TrimSuffix(line, "|"), "|")
	var (
		cells   []string
		cur     strings.Builder
		escaped bool
		inCode  bool
	)
	for _, r := range trimmed {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case r == '\\' && !inCode:
			escaped = true
		case r == '`':
			inCode = !inCode
			cur.WriteRune(r)
		case r == '|' && !inCode:
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	if escaped {
		cur.WriteByte('\\')
	}
	cells = append(cells, strings.TrimSpace(cur.String()))
	return cells
}

func isSeparatorRow(cells []string) bool {
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		if !strings.Contains(c, "-") || strings.Trim(c, ":- ") != "" {
			return false
		}
	}
	return true
}

func TestHeldBackIsCurrent(t *testing.T) {
	data, err := os.ReadFile("held-back.md")
	if err != nil {
		t.Fatalf("read held-back.md: %v", err)
	}
	if err := checkHeldBack(string(data), time.Now().UTC(), maxHeldBackAgeDays); err != nil {
		t.Fatal(err)
	}
}

func TestCheckHeldBack(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{
			name: "fresh entries pass including inline code pipe",
			content: `
| What | Reason | Ends when | Last reviewed |
| --- | --- | --- | --- |
| foo | uses ` + "`a | b`" + ` and x\|y | baz | 2026-12-23 |
| qux | old | fix | 2026-10-25 |
`,
		},
		{
			name: "empty review table passes when all items resolved",
			content: `
| What | Reason | Ends when | Last reviewed |
| --- | --- | --- | --- |
`,
		},
		{
			name: "entry older than 60 days fails",
			content: `
| What | Reason | Ends when | Last reviewed |
| --- | --- | --- | --- |
| stale-pkg | waiting | fixed | 2026-10-24 |
`,
			wantErr: "61 days ago, limit is 60 days",
		},
		{
			name: "future date fails",
			content: `
| What | Reason | Ends when | Last reviewed |
| --- | --- | --- | --- |
| future-pkg | waiting | fixed | 2026-12-26 |
`,
			wantErr: "in the future",
		},
		{
			name: "malformed date fails",
			content: `
| What | Last reviewed |
| --- | --- |
| bad-pkg | Dec 2026 |
`,
			wantErr: "invalid Last reviewed date",
		},
		{
			name: "second table with misspelled Last reviewed header fails",
			content: `
| What | Last reviewed |
| --- | --- |
| foo | 2026-12-23 |

| What | Last review |
| --- | --- |
| stale | 2020-01-01 |
`,
			wantErr: "missing a 'Last reviewed' column",
		},
		{
			name: "no review table fails",
			content: `
| What | Note |
| --- | --- |
| foo | bar |
`,
			wantErr: "missing a 'Last reviewed' column",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := checkHeldBack(tc.content, now, maxHeldBackAgeDays)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}
