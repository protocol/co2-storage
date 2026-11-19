package api

import "testing"

// TestSortDirection checks that only ASC or DESC (any case, surrounding
// whitespace ignored) reach the search functions, and that anything else is
// dropped so the SQL function applies its own default direction.
func TestSortDirection(t *testing.T) {
	cases := map[string]string{
		"":             "",
		"asc":          "ASC",
		" Desc ":       "DESC",
		"DESC":         "DESC",
		"ascending":    "",
		"ASC, name":    "",
		"DESC NULLS 1": "",
	}
	for in, want := range cases {
		if got := sortDirection(in); got != want {
			t.Errorf("sortDirection(%q) = %q, want %q", in, got, want)
		}
	}
}
