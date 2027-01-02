package envmanage

import (
	"fmt"
	"strings"
)

type importLineError struct {
	line int
	code string
}

func (e *importLineError) Error() string { return fmt.Sprintf("line %d: %s", e.line, e.code) }
func (e *importLineError) Unwrap() error { return ErrInvalid }

// ParseEnvText parses dotenv-style text into key/value pairs. It accepts
// "KEY=VALUE", "export KEY=VALUE", single-quoted raw values, double-quoted
// values with \n, \t, \r, \" and \\ escapes, multi-line quoted values,
// full-line comments and inline comments introduced by whitespace followed
// by '#'. Errors carry the one-based line number.
func ParseEnvText(text string) ([]ImportItem, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	items := make([]ImportItem, 0)
	seen := make(map[string]int)
	pos, line := 0, 1
	length := len(text)
	skipToEOL := func() {
		for pos < length && text[pos] != '\n' {
			pos++
		}
	}
	for pos < length {
		// Skip leading whitespace and comments/blank lines.
		for pos < length && (text[pos] == ' ' || text[pos] == '\t') {
			pos++
		}
		if pos >= length {
			break
		}
		if text[pos] == '\n' {
			pos++
			line++
			continue
		}
		if text[pos] == '#' {
			skipToEOL()
			continue
		}
		startLine := line
		if strings.HasPrefix(text[pos:], "export") && pos+6 < length && (text[pos+6] == ' ' || text[pos+6] == '\t') {
			pos += 6
			for pos < length && (text[pos] == ' ' || text[pos] == '\t') {
				pos++
			}
		}
		keyStart := pos
		for pos < length && text[pos] != '=' && text[pos] != '\n' {
			pos++
		}
		if pos >= length || text[pos] != '=' {
			return nil, &importLineError{startLine, "invalid_line"}
		}
		key := strings.TrimRight(text[keyStart:pos], " \t")
		pos++ // consume '='
		if !validKey(key) {
			return nil, &importLineError{startLine, "invalid_line"}
		}
		if _, ok := seen[key]; ok {
			return nil, &importLineError{startLine, "duplicate_key"}
		}
		for pos < length && (text[pos] == ' ' || text[pos] == '\t') && text[pos] != '\n' {
			pos++
		}
		var value strings.Builder
		if pos < length && (text[pos] == '\'' || text[pos] == '"') {
			quote := text[pos]
			pos++
			closed := false
			for pos < length {
				ch := text[pos]
				if ch == '\n' {
					line++
					value.WriteByte('\n')
					pos++
					continue
				}
				if ch == quote {
					pos++
					closed = true
					break
				}
				if quote == '"' && ch == '\\' {
					pos++
					if pos >= length {
						return nil, &importLineError{startLine, "invalid_line"}
					}
					escaped := text[pos]
					if escaped == '\n' {
						line++
					}
					switch escaped {
					case 'n':
						value.WriteByte('\n')
					case 't':
						value.WriteByte('\t')
					case 'r':
						value.WriteByte('\r')
					case '"':
						value.WriteByte('"')
					case '\\':
						value.WriteByte('\\')
					default:
						value.WriteByte('\\')
						value.WriteByte(escaped)
					}
					pos++
					continue
				}
				value.WriteByte(ch)
				pos++
			}
			if !closed {
				return nil, &importLineError{startLine, "invalid_line"}
			}
			for pos < length && (text[pos] == ' ' || text[pos] == '\t') {
				pos++
			}
			if pos < length && text[pos] == '#' {
				skipToEOL()
			}
			if pos < length && text[pos] != '\n' {
				return nil, &importLineError{startLine, "invalid_line"}
			}
		} else {
			for pos < length && text[pos] != '\n' {
				ch := text[pos]
				if ch == '#' && (value.Len() == 0 || value.String()[value.Len()-1] == ' ' || value.String()[value.Len()-1] == '\t') {
					skipToEOL()
					break
				}
				value.WriteByte(ch)
				pos++
			}
			result := strings.TrimRight(value.String(), " \t")
			value.Reset()
			value.WriteString(result)
		}
		parsed := value.String()
		if !validValue(parsed) {
			return nil, &importLineError{startLine, "invalid_line"}
		}
		seen[key] = startLine
		items = append(items, ImportItem{Key: key, Value: parsed, line: startLine})
		if pos < length && text[pos] == '\n' {
			pos++
			line++
		}
	}
	return items, nil
}

// FormatEnv renders variables as dotenv text. With includeValues false only
// KEY= template lines are emitted.
func FormatEnv(items []ImportItem, includeValues bool) string {
	var out strings.Builder
	for _, item := range items {
		out.WriteString(item.Key)
		out.WriteByte('=')
		if includeValues {
			out.WriteString(quoteEnvValue(item.Value))
		}
		out.WriteByte('\n')
	}
	return out.String()
}

func quoteEnvValue(value string) string {
	if value == "" {
		return ""
	}
	needsQuote := strings.HasPrefix(value, "'") || strings.HasPrefix(value, " ") || strings.HasSuffix(value, " ") || strings.HasPrefix(value, "\t") || strings.HasSuffix(value, "\t")
	if !needsQuote {
		for _, ch := range value {
			if ch == '\n' || ch == '\r' || ch == '\t' || ch == '"' || ch == '\\' || ch == '#' {
				needsQuote = true
				break
			}
		}
	}
	if !needsQuote {
		return value
	}
	var out strings.Builder
	out.WriteByte('"')
	for _, ch := range value {
		switch ch {
		case '\n':
			out.WriteString("\\n")
		case '\r':
			out.WriteString("\\r")
		case '\t':
			out.WriteString("\\t")
		case '"':
			out.WriteString("\\\"")
		case '\\':
			out.WriteString("\\\\")
		default:
			out.WriteRune(ch)
		}
	}
	out.WriteByte('"')
	return out.String()
}
