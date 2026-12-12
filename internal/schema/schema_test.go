package schema

import "testing"

func TestCurrentMatchesImplementedSchema(t *testing.T) {
	if Current() != (Range{Min: 0, Max: 16}) {
		t.Fatal("compatibility must match the implemented migrations")
	}
}
