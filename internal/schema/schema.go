package schema

import (
	_ "embed"
	"encoding/json"
)

type Range struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

//go:embed compatibility.json
var definition []byte

var current = func() Range {
	var value Range
	if err := json.Unmarshal(definition, &value); err != nil || value.Min < 0 || value.Max < value.Min {
		panic("invalid embedded schema compatibility")
	}
	return value
}()

func Current() Range { return current }
