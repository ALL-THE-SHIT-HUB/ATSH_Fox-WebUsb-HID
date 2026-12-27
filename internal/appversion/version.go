// Package appversion defines the version advertised by the native host.
package appversion

import (
	"strconv"
	"strings"
)

const Current = "0.4.1"

// Parse accepts three canonical decimal components, each at most nine digits.
func Parse(text string) ([3]int, bool) {
	var parts [3]int
	for i := range parts {
		number, rest, more := strings.Cut(text, ".")
		if more != (i < len(parts)-1) || len(number) == 0 || len(number) > 9 || len(number) > 1 && number[0] == '0' {
			return parts, false
		}
		for j := range len(number) {
			if number[j] < '0' || number[j] > '9' {
				return parts, false
			}
		}
		parts[i], _ = strconv.Atoi(number)
		text = rest
	}
	return parts, true
}
