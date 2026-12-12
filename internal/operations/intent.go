package operations

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

func ValidRequestID(value string) bool { return validHex(value, 32) }

func validHex(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for _, c := range value {
		if c < '0' || c > '9' && c < 'a' || c > 'f' {
			return false
		}
	}
	return true
}

func cleanText(value string, limit int, empty bool) bool {
	if len(value) > limit || !empty && value == "" || !utf8.ValidString(value) {
		return false
	}
	for _, c := range value {
		if c < 32 || c == 127 {
			return false
		}
	}
	return true
}

// Type-tagged JSON preserves exact numbers without confusing numeric values
// with strings or user objects. Object order is normalized by encoding/json.
type canonicalValue struct {
	Type  string `json:"type"`
	Value any    `json:"value"`
}

func canonicalJSON(data []byte) (canonicalValue, error) {
	return canonicalJSONLimit(data, MaxJSON)
}

func canonicalJSONLimit(data []byte, maxBytes int) (canonicalValue, error) {
	if len(data) == 0 || len(data) > maxBytes || !utf8.Valid(data) {
		return canonicalValue{}, ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	nodes := 0
	var read func(int) (canonicalValue, error)
	read = func(depth int) (canonicalValue, error) {
		nodes++
		if depth > 32 || nodes > 10000 {
			return canonicalValue{}, ErrInvalid
		}
		token, err := decoder.Token()
		if err != nil {
			return canonicalValue{}, ErrInvalid
		}
		switch value := token.(type) {
		case json.Delim:
			if value == '{' {
				object := make(map[string]canonicalValue)
				for decoder.More() {
					key, err := decoder.Token()
					if err != nil {
						return canonicalValue{}, ErrInvalid
					}
					name, ok := key.(string)
					if !ok {
						return canonicalValue{}, ErrInvalid
					}
					if _, exists := object[name]; exists {
						return canonicalValue{}, ErrInvalid
					}
					child, err := read(depth + 1)
					if err != nil {
						return canonicalValue{}, err
					}
					object[name] = child
				}
				if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
					return canonicalValue{}, ErrInvalid
				}
				return canonicalValue{"object", object}, nil
			}
			if value == '[' {
				array := make([]canonicalValue, 0)
				for decoder.More() {
					child, err := read(depth + 1)
					if err != nil {
						return canonicalValue{}, err
					}
					array = append(array, child)
				}
				if end, err := decoder.Token(); err != nil || end != json.Delim(']') {
					return canonicalValue{}, ErrInvalid
				}
				return canonicalValue{"array", array}, nil
			}
		case json.Number:
			text := value.String()
			if len(text) > 128 {
				return canonicalValue{}, ErrInvalid
			}
			if index := strings.IndexAny(text, "eE"); index >= 0 {
				exponent, err := strconv.ParseInt(text[index+1:], 10, 32)
				if err != nil || exponent < -1000 || exponent > 1000 {
					return canonicalValue{}, ErrInvalid
				}
			}
			number, ok := new(big.Rat).SetString(text)
			if !ok {
				return canonicalValue{}, ErrInvalid
			}
			return canonicalValue{"number", number.RatString()}, nil
		case string:
			return canonicalValue{"string", value}, nil
		case bool:
			return canonicalValue{"boolean", value}, nil
		case nil:
			return canonicalValue{"null", nil}, nil
		}
		return canonicalValue{}, ErrInvalid
	}
	value, err := read(0)
	if err != nil {
		return canonicalValue{}, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return canonicalValue{}, ErrInvalid
	}
	return value, nil
}

func Digest(principal string, intent Intent) (string, error) {
	if !cleanText(principal, 200, false) || !namePattern.MatchString(intent.Kind) || !namePattern.MatchString(intent.ResourceType) || !cleanText(intent.ResourceID, 200, true) || len(intent.Revisions) > 256 || len(intent.Versions) > 256 {
		return "", ErrInvalid
	}
	for key, revision := range intent.Revisions {
		if !cleanText(key, 200, false) || revision < 0 {
			return "", ErrInvalid
		}
	}
	for key, version := range intent.Versions {
		if !cleanText(key, 200, false) || !validHex(version, 64) {
			return "", ErrInvalid
		}
	}
	if intent.Revisions == nil {
		intent.Revisions = map[string]int64{}
	}
	if intent.Versions == nil {
		intent.Versions = map[string]string{}
	}
	if len(intent.Options) == 0 {
		intent.Options = json.RawMessage(`{}`)
	}
	options, err := canonicalJSON(intent.Options)
	if err != nil || options.Type != "object" {
		return "", ErrInvalid
	}
	data, err := json.Marshal(struct {
		Principal string         `json:"principal"`
		Intent    Intent         `json:"intent"`
		Options   canonicalValue `json:"options"`
	}{principal, Intent{Kind: intent.Kind, ResourceType: intent.ResourceType, ResourceID: intent.ResourceID, Revisions: intent.Revisions, Versions: intent.Versions}, options})
	if err != nil {
		return "", ErrInvalid
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

func ValidateObject(data []byte) error {
	return ValidateObjectLimit(data, MaxJSON)
}

// ValidateObjectLimit retains strict parsing without raising other actions' limits.
func ValidateObjectLimit(data []byte, maxBytes int) error {
	value, err := canonicalJSONLimit(data, maxBytes)
	if err != nil || value.Type != "object" {
		return ErrInvalid
	}
	return nil
}
