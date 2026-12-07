package migrate

import (
	"regexp"
	"strings"
)

// splitStatements splits a script on semicolons outside quotes and comments,
// so a script can be checked statement by statement.
func splitStatements(script string) []string {
	var out []string
	var b strings.Builder
	flush := func() {
		if s := strings.TrimSpace(b.String()); s != "" {
			out = append(out, s)
		}
		b.Reset()
	}
	for i := 0; i < len(script); i++ {
		c := script[i]
		switch {
		case c == '-' && strings.HasPrefix(script[i:], "--") && (i+2 == len(script) || strings.ContainsRune(" \t\r\n", rune(script[i+2]))),
			c == '#':
			for i < len(script) && script[i] != '\n' {
				i++
			}
			b.WriteByte('\n')
		case c == '/' && strings.HasPrefix(script[i:], "/*"):
			end := strings.Index(script[i+2:], "*/")
			if end < 0 {
				end = len(script) - i - 2
			}
			b.WriteString(script[i : i+2+end+2])
			i += 2 + end + 1
		case c == '\'' || c == '"' || c == '`':
			b.WriteByte(c)
			for i++; i < len(script); i++ {
				b.WriteByte(script[i])
				if script[i] == '\\' && c != '`' && i+1 < len(script) {
					i++
					b.WriteByte(script[i])
					continue
				}
				if script[i] == c {
					break
				}
			}
		case c == ';':
			flush()
		default:
			b.WriteByte(c)
		}
	}
	flush()
	return out
}

var (
	dataKeywords     = []string{"UPDATE", "INSERT", "DELETE", "REPLACE", "DROP", "TRUNCATE", "RENAME", "LOAD"}
	alterTablePrefix = regexp.MustCompile(`(?i)\bALTER\s+TABLE\b`)
	alterRewrite     = regexp.MustCompile(`(?i)\b(MODIFY|CHANGE|CONVERT|DROP|RENAME)\b`)
)

// nonAdditive returns why stmt is more than additive DDL: a data change, a
// drop, or an ALTER that rewrites existing columns. It returns "" for
// CREATE/ALTER ... ADD and the SET/PREPARE guards around them.
func nonAdditive(stmt string) string {
	fields := strings.Fields(stmt)
	if len(fields) == 0 {
		return ""
	}
	lead := strings.ToUpper(strings.TrimLeft(fields[0], "("))
	for _, k := range dataKeywords {
		if lead == k {
			return k
		}
	}
	if alterTablePrefix.MatchString(stmt) {
		if m := alterRewrite.FindString(stmt); m != "" {
			return "ALTER TABLE ... " + strings.ToUpper(m)
		}
	}
	return ""
}
