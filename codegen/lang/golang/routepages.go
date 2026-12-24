package golang

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// sharedPageSize is the fewest bytes worth a constant of their own: a smaller
// run saves little and breaks the pages into more pieces to read.
const sharedPageSize = 4096

// pagePart is a piece of a baked page: text of its own, or the shared run at
// an index.
type pagePart struct {
	text   string
	shared int
}

// sharePages splits pages into the runs of lines every one of them has and
// what each has between them. A route's page carries the whole program's
// script, so two pages differ in a few dozen lines of some thousands.
func sharePages(pages []string) (shared []string, parts [][]pagePart) {
	parts = make([][]pagePart, len(pages))
	if len(pages) < 2 {
		for i, p := range pages {
			parts[i] = []pagePart{{text: p, shared: -1}}
		}
		return nil, parts
	}
	lines := make([][]string, len(pages))
	for i, p := range pages {
		lines[i] = strings.SplitAfter(p, "\n")
	}
	var split func(regions [][]string)
	split = func(regions [][]string) {
		at, n := longestShared(regions)
		if n == 0 {
			for i, r := range regions {
				if text := strings.Join(r, ""); text != "" {
					parts[i] = append(parts[i], pagePart{text: text, shared: -1})
				}
			}
			return
		}
		before, after := make([][]string, len(regions)), make([][]string, len(regions))
		for i, r := range regions {
			before[i], after[i] = r[:at[i]], r[at[i]+n:]
		}
		split(before)
		for i := range parts {
			parts[i] = append(parts[i], pagePart{shared: len(shared)})
		}
		shared = append(shared, strings.Join(regions[0][at[0]:at[0]+n], ""))
		split(after)
	}
	split(lines)
	return shared, parts
}

// longestShared is the largest run of lines every region has, as where it
// starts in each and how many lines it is, or no lines where none is worth
// sharing. It grows each run from a line written once in every region.
func longestShared(regions [][]string) (at []int, n int) {
	where := make([]map[string]int, len(regions))
	for i, r := range regions {
		where[i] = make(map[string]int, len(r))
		for j, line := range r {
			if _, twice := where[i][line]; twice {
				j = -1
			}
			where[i][line] = j
		}
	}
	first := regions[0]
	same := func(at []int, off int) bool {
		for i, r := range regions {
			if k := at[i] + off; k < 0 || k >= len(r) || r[k] != first[at[0]+off] {
				return false
			}
		}
		return true
	}
	size := sharedPageSize - 1
	for j := 0; j < len(first); j++ {
		starts := make([]int, len(regions))
		for i := range regions {
			k, ok := where[i][first[j]]
			if !ok || k < 0 {
				starts = nil
				break
			}
			starts[i] = k
		}
		if starts == nil {
			continue
		}
		from, to := 0, 1
		for j+from-1 >= 0 && same(starts, from-1) {
			from--
		}
		for j+to < len(first) && same(starts, to) {
			to++
		}
		bytes := 0
		for _, line := range first[j+from : j+to] {
			bytes += len(line)
		}
		if bytes > size {
			size, n = bytes, to-from
			at = slices.Clone(starts)
			for i := range at {
				at[i] += from
			}
		}
		j += to - 1
	}
	return at, n
}

// goText spells s as a Go string, raw where a raw one can hold it.
func goText(s string) string {
	if !strings.Contains(s, "\n") || strings.ContainsAny(s, "\r\x00\ufeff") || !utf8.ValidString(s) {
		return strconv.Quote(s)
	}
	return "`" + strings.ReplaceAll(s, "`", "` + \"`\" + `") + "`"
}
