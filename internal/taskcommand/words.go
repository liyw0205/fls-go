package taskcommand

import (
	"errors"
	"path/filepath"
	"strings"

	"fls-go/internal/runtimecap"
)

// CheckPlatform checks the panel's declarative task statements, not arbitrary
// shell text. Arbitrary shell commands are a separate, intentional feature.
func CheckPlatform(raw, goos string) error {
	for _, line := range strings.FieldsFunc(raw, func(r rune) bool { return r == '\r' || r == '\n' }) {
		if !IsTaskLine(line) {
			continue
		}
		parts, err := SplitWords(strings.TrimSpace(line))
		if err == nil && len(parts) > 1 {
			if err := runtimecap.CheckType(filepath.Ext(parts[1]), goos); err != nil {
				return err
			}
		}
	}
	return nil
}

func IsTaskLine(line string) bool {
	line = strings.TrimSpace(line)
	return line == "task" || strings.HasPrefix(line, "task ") || strings.HasPrefix(line, "task\t")
}

// SplitWords preserves the execution parser's legacy shlex-compatible grammar.
func SplitWords(value string) ([]string, error) {
	words := make([]string, 0)
	var word strings.Builder
	var quote rune
	started, escaped := false, false
	for _, character := range value {
		if escaped {
			// In double quotes only a quote or backslash consumes the escape.
			if quote == '"' && character != '"' && character != '\\' {
				word.WriteRune('\\')
			}
			word.WriteRune(character)
			started, escaped = true, false
			continue
		}
		if quote == '\'' {
			if character == '\'' {
				quote = 0
			} else {
				word.WriteRune(character)
			}
			started = true
			continue
		}
		if quote == '"' {
			switch character {
			case '"':
				quote = 0
			case '\\':
				escaped = true
			default:
				word.WriteRune(character)
			}
			started = true
			continue
		}
		switch {
		case character == '\'' || character == '"':
			quote, started = character, true
		case character == '\\':
			escaped, started = true, true
		case character == ' ' || character == '\t':
			if started {
				words = append(words, word.String())
				word.Reset()
				started = false
			}
		default:
			word.WriteRune(character)
			started = true
		}
	}
	if escaped || quote != 0 {
		return nil, errors.New("unterminated escape or quote")
	}
	if started {
		words = append(words, word.String())
	}
	return words, nil
}
