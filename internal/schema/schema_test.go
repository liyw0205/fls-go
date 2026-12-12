package schema

import "testing"

func TestCurrentMatchesImplementedSchema(t *testing.T) {
	if Current() != (Range{Min: 0, Max: 14}) {
		t.Fatal("compatibility must match the implemented migrations")
	}
}
