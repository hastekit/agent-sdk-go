package qdrant

import (
	"errors"
	"math"
	"testing"

	"github.com/qdrant/go-client/qdrant"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// IDs sharing a long prefix used to map to the same point, so one chunk
// silently overwrote, or deleted, another.
func TestPointIDsDoNotCollideOnSharedPrefix(t *testing.T) {
	ids := []string{
		"confluence:page:1001#chunk-0",
		"confluence:page:2002#chunk-7",
		"gmail:thread:abc:0",
		"gmail:thread:abc:1",
		"0123456789abcdef-a",
		"0123456789abcdef-b",
		"",
	}
	seen := map[string]string{}
	for _, id := range ids {
		point := stringIDToPointID(id)
		require.NotEmpty(t, point.GetUuid(), "point IDs are UUIDs")
		if other, ok := seen[point.GetUuid()]; ok {
			t.Fatalf("%q and %q map to the same point %s", id, other, point.GetUuid())
		}
		seen[point.GetUuid()] = id
	}
	assert.Equal(t, stringIDToPointID("x").GetUuid(), stringIDToPointID("x").GetUuid(), "the mapping is stable")
}

func TestBuildFilterExpressesListsAsAnyOf(t *testing.T) {
	for name, value := range map[string]any{
		"[]string": []string{"eng", "hr"},
		"[]any":    []any{"eng", "hr"},
	} {
		t.Run(name, func(t *testing.T) {
			f, err := buildFilter(map[string]any{"allowed_groups": value})
			require.NoError(t, err)
			require.Len(t, f.Must, 1)
			keywords := f.Must[0].GetField().GetMatch().GetKeywords().GetStrings()
			assert.ElementsMatch(t, []string{"eng", "hr"}, keywords)
		})
	}

	for name, value := range map[string]any{
		"[]any of JSON numbers": []any{float64(1), float64(2)},
		"[]int":                 []int{1, 2},
		"[]int64":               []int64{1, 2},
	} {
		t.Run(name, func(t *testing.T) {
			f, err := buildFilter(map[string]any{"project": value})
			require.NoError(t, err)
			anyOf := f.Must[0].GetFilter().GetShould()
			require.Len(t, anyOf, 2)
			assert.Equal(t, 1.0, anyOf[0].GetField().GetRange().GetGte())
			assert.Equal(t, 2.0, anyOf[1].GetField().GetRange().GetLte())
		})
	}
}

// Numbers are matched as a closed range so a payload stored as a float (any
// JSON-decoded number) matches an integer filter, and the reverse.
func TestBuildFilterMatchesNumbersByValue(t *testing.T) {
	for name, value := range map[string]any{"int": 3, "int32": int32(3), "uint8": uint8(3), "JSON number": float64(3)} {
		t.Run(name, func(t *testing.T) {
			f, err := buildFilter(map[string]any{"version": value})
			require.NoError(t, err)
			r := f.Must[0].GetField().GetRange()
			require.NotNil(t, r)
			assert.Equal(t, 3.0, r.GetGte())
			assert.Equal(t, 3.0, r.GetLte())
		})
	}

	f, err := buildFilter(map[string]any{"score": 1.5})
	require.NoError(t, err)
	assert.Equal(t, 1.5, f.Must[0].GetField().GetRange().GetGte())
}

func TestBuildFilterAcceptsScalars(t *testing.T) {
	f, err := buildFilter(map[string]any{
		"space":    "ENG",
		"archived": false,
		"version":  float64(3),
		"owner":    int32(7),
	})
	require.NoError(t, err)
	require.Len(t, f.Must, 4, "every condition is kept")
}

// A condition it cannot express must fail the search, not drop out of it.
func TestBuildFilterRejectsWhatItCannotExpress(t *testing.T) {
	for name, value := range map[string]any{
		"map":           map[string]any{"gte": 3},
		"nil":           nil,
		"mixed list":    []any{"eng", 3},
		"list of bools": []any{true},
		"struct":        struct{}{},
		"NaN":           math.NaN(),
	} {
		t.Run(name, func(t *testing.T) {
			f, err := buildFilter(map[string]any{"space": "ENG", "field": value})
			require.Error(t, err)
			assert.False(t, errors.Is(err, errMatchesNothing))
			assert.Nil(t, f)
		})
	}
}

// Metadata in the shapes callers naturally hold it in converts instead of
// panicking inside the Qdrant client.
func TestNormalizePayloadAcceptsTypedSlicesAndMaps(t *testing.T) {
	values, err := qdrant.TryValueMap(normalizePayload(map[string]any{
		"groups": []string{"eng", "hr"},
		"ranks":  []int{1, 2},
		"small":  int8(4),
		"nested": map[string][]string{"owners": {"ada"}},
		"plain":  "x",
	}))
	require.NoError(t, err)
	assert.Len(t, values["groups"].GetListValue().GetValues(), 2)
	assert.Equal(t, int64(4), values["small"].GetIntegerValue())
	assert.Len(t, values["nested"].GetStructValue().GetFields()["owners"].GetListValue().GetValues(), 1)
}

// An any-of over an empty list matches nothing: a user in no groups sees
// nothing, rather than everything.
func TestBuildFilterEmptyListMatchesNothing(t *testing.T) {
	for name, value := range map[string]any{"[]string": []string{}, "[]any": []any{}, "[]int": []int{}} {
		t.Run(name, func(t *testing.T) {
			_, err := buildFilter(map[string]any{"allowed_groups": value})
			assert.ErrorIs(t, err, errMatchesNothing)
		})
	}
}

func TestPointIDToString(t *testing.T) {
	assert.Equal(t, "42", pointIDToString(qdrant.NewIDNum(42)))
	id := stringIDToPointID("doc")
	assert.Equal(t, id.GetUuid(), pointIDToString(id))
}
