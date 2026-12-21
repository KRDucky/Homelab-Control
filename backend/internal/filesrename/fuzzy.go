// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package filesrename

import "unicode/utf8"

// Enumerate nonempty regions within the length bound. For each start,
// extend one Levenshtein row at a time, computing only the diagonal band
// reachable with MaxDist edits. Count regions, not alternative edit paths.
func (s Step) fuzzy(name string) (string, error) {
	text := []rune(name)
	k := s.MaxDist
	if len(s.Find) > (len(text)+k)*utf8.UTFMax {
		return name, nil
	}
	needle := []rune(s.Find)
	m := len(needle)
	if m > len(text)+k {
		return name, nil
	}
	best, start, end := k+1, 0, 0
	tie := false
	var row [258]int // 255 source runes + 2 edits + empty prefix
	for a := 0; a+m-k <= len(text) && a < len(text); a++ {
		for j := 0; j <= min(m, k+1); j++ {
			row[j] = j
		}
		for length := 1; length <= min(len(text)-a, m+k); length++ {
			lo, hi := max(1, length-k), min(m, length+k)
			diag := row[lo-1]
			row[lo-1] = length
			if lo > 1 {
				row[lo-1] = k + 1
			}
			for j := lo; j <= hi; j++ {
				cost := 0
				if needle[j-1] != text[a+length-1] {
					cost = 1
				}
				above := row[j]
				row[j] = min(diag+cost, above+1, row[j-1]+1)
				diag = above
			}
			if hi < m {
				row[hi+1] = k + 1
				continue
			}
			if row[m] < best {
				best, start, end, tie = row[m], a, a+length, false
			} else if row[m] == best {
				tie = true
			}
		}
	}
	threshold := s.Threshold
	if threshold == 0 && !s.ThresholdSet {
		threshold = 0.8
	}
	if tie || best > k || 1-float64(best)/float64(max(m, end-start)) < threshold {
		return name, nil
	}
	if len(s.Replace) > 255 {
		return "", ErrBadName
	}
	return string(text[:start]) + s.Replace + string(text[end:]), nil
}
