package usercmd

import (
	"errors"
	"strings"
)

// Split breaks a command line into words, for a program run without a shell:
// blanks separate, 'single' quotes are literal, "double" quotes allow \" and
// \\, and outside quotes a backslash keeps the next character. Nothing is
// expanded — no variables, no globs, no pipes.
func Split(line string) ([]string, error) {
	var (
		words []string
		cur   strings.Builder
		have  bool
		quote rune
	)
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\\':
			if i+1 == len(rs) {
				return nil, errors.New("ends in a lone backslash")
			}
			next := rs[i+1]
			if quote == '"' && next != '"' && next != '\\' {
				cur.WriteRune(r) // literal, as in a shell
				continue
			}
			i++
			cur.WriteRune(next)
			have = true
		case quote == '"':
			if r == '"' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, have = r, true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if have {
				words = append(words, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteRune(r)
			have = true
		}
	}
	if quote != 0 {
		return nil, errors.New("a quote is not closed")
	}
	if have {
		words = append(words, cur.String())
	}
	return words, nil
}
