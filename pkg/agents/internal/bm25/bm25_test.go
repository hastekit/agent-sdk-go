package bm25

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTokenize(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"get_user_by_id", []string{"get", "user", "id"}},
		{"getUserByID", []string{"get", "user", "id"}},
		{"HTTPServer-config", []string{"http", "server", "config"}},
		{"List the user's calendar events", []string{"list", "user", "calendar", "event"}},
		{"Queries, Boxes and Statuses", []string{"query", "box", "status"}},
		{"address status analysis", []string{"address", "status", "analysis"}},
		{"oauth2 v3", []string{"oauth2", "v3"}},
		{"", nil},
	} {
		require.Equal(t, tc.want, Tokenize(tc.in), tc.in)
	}
}

func docs(texts ...string) [][]Field {
	out := make([][]Field, len(texts))
	for i, t := range texts {
		out[i] = []Field{{Text: t, Weight: 1}}
	}
	return out
}

// A word every document has says little; the rare one decides.
func TestSearch_RareTermsOutweighCommonOnes(t *testing.T) {
	ix := New(docs(
		"send a message to a user",
		"look up a user by email",
		"delete a user account",
	))
	got := ix.Search("user email", 0)
	require.NotEmpty(t, got)
	require.Equal(t, 1, got[0].Doc)
	require.Len(t, got, 3, "every document shares 'user'")
}

func TestSearch_FieldWeightRanksNameMatchesHigher(t *testing.T) {
	ix := New([][]Field{
		{{Text: "send_message", Weight: 3}, {Text: "Posts text somewhere, like an invoice reminder", Weight: 1}},
		{{Text: "create_invoice", Weight: 3}, {Text: "Makes a new document for billing", Weight: 1}},
	})
	got := ix.Search("invoice", 0)
	require.Len(t, got, 2)
	require.Equal(t, 1, got[0].Doc, "a match in the name outranks one in the description")
}

func TestSearch_ShorterDocumentWinsATie(t *testing.T) {
	ix := New(docs(
		"weather forecast for a city, with hourly detail, alerts, radar and historical records",
		"weather forecast",
	))
	got := ix.Search("forecast", 0)
	require.Equal(t, 1, got[0].Doc)
}

func TestSearch_LimitNoMatchAndEmptyIndex(t *testing.T) {
	ix := New(docs("alpha beta", "beta gamma", "gamma delta"))
	require.Len(t, ix.Search("beta gamma", 1), 1)
	require.Empty(t, ix.Search("omega", 0))
	require.Empty(t, ix.Search("the of and", 0), "stop words alone match nothing")
	require.Empty(t, New(nil).Search("anything", 0))
}

func TestSearch_EqualScoresKeepIndexOrder(t *testing.T) {
	ix := New(docs("refund order", "refund order", "refund order"))
	got := ix.Search("refund", 0)
	require.Equal(t, []int{0, 1, 2}, []int{got[0].Doc, got[1].Doc, got[2].Doc})
}
