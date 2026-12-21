// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package filesrename

import (
	"strings"
	"unicode"
)

func decimal(n, width int) string {
	var b [20]byte
	i := len(b)
	for {
		i--
		b[i] = byte(n%10) + '0'
		n /= 10
		if n == 0 {
			break
		}
	}
	return strings.Repeat("0", max(0, width-len(b)+i)) + string(b[i:])
}

// {i} is the original one-based index. {n} counts from one in assignment
// order. Numeric fields accept a zero-padded width, for example {i:03}.
func render(pattern, name string, i, n int) (string, error) {
	stem, ext := split(name)
	var b strings.Builder
	overflow := false
	for len(pattern) > 0 {
		var value string
		switch {
		case strings.HasPrefix(pattern, "{{"), strings.HasPrefix(pattern, "}}"):
			value, pattern = pattern[:1], pattern[2:]
		case pattern[0] == '}':
			return "", ErrBadStep
		case pattern[0] == '{':
			field, rest, ok := strings.Cut(pattern[1:], "}")
			if !ok {
				return "", ErrBadStep
			}
			pattern = rest
			key, mod, hasMod := strings.Cut(field, ":")
			switch key {
			case "name":
				value = name
			case "stem":
				value = stem
			case "ext":
				value = ext
			case "i", "n":
				num := i
				if key == "n" {
					num = n
				}
				width := 0
				if hasMod && strings.HasPrefix(mod, "0") && len(mod) > 1 {
					for _, c := range mod {
						if c < '0' || c > '9' {
							return "", ErrBadStep
						}
						width = min(256, width*10+int(c-'0'))
					}
					hasMod = false
				}
				value = decimal(num, width)
			default:
				return "", ErrBadStep
			}
			if hasMod {
				switch mod {
				case "upper":
					value = strings.Map(unicode.ToUpper, value)
				case "lower":
					value = strings.Map(unicode.ToLower, value)
				default:
					return "", ErrBadStep
				}
			}
		default:
			end := strings.IndexAny(pattern, "{}")
			if end < 0 {
				end = len(pattern)
			}
			value, pattern = pattern[:end], pattern[end:]
		}
		// Keep parsing after overflow so malformed fields still fail preflight.
		if len(value) > 255-b.Len() {
			overflow = true
		} else {
			b.WriteString(value)
		}
	}
	if overflow {
		return "", ErrBadName
	}
	return b.String(), nil
}

func Preset(name string) ([]Step, error) {
	switch name {
	case "lowercase":
		return []Step{{Op: "template", Template: "{name:lower}"}}, nil
	case "uppercase":
		return []Step{{Op: "template", Template: "{name:upper}"}}, nil
	case "spaces-to-underscores":
		return []Step{{Op: "find-replace", Find: " ", Replace: "_"}}, nil
	case "strip-extension":
		return []Step{{Op: "extension", Action: "remove"}}, nil
	case "numbered-copies":
		return []Step{{Op: "number"}}, nil
	case "web-safe":
		return []Step{{Op: "find-replace", Find: " ", Replace: "-"}, {Op: "template", Template: "{name:lower}"}}, nil
	}
	return nil, ErrBadStep
}
