package transit

import (
	"regexp"
	"strconv"
	"strings"
)

// Mention is transit access stated in a listing's text.
type Mention struct {
	Line     string  // "U6", "S45", "49"; empty when only the mode is named
	Kind     Kind    // mode
	Distance float64 // metres; estimated from walking minutes or assumed
	Assumed  bool    // no distance stated; Distance is AssumedDistance
}

// AssumedDistance is used for a mention without any distance or walking time
// ("Nähe U6"). Ads mention transit when it's reasonably close.
const AssumedDistance = 500.0

// walkSpeed converts walking minutes to metres (about 4.8 km/h).
const walkSpeed = 80.0

var (
	// "U-Bahn <500m", "Straßenbahn <1.000m" (portal-generated distance block).
	reModeDist = regexp.MustCompile(`(?i)(u-?bahn|s-?bahn|straßenbahn|strassenbahn)\s*<\s*(\d{1,2}(?:\.\d{3})?|\d{1,4})\s*m\b`)
	reULine    = regexp.MustCompile(`\bU([1-6])\b`)
	reSLine    = regexp.MustCompile(`\bS(\d{1,2})\b`)
	// Tram line numbers after "Straßenbahn(linie[n]) …" or "Linie(n) …".
	reTramList = regexp.MustCompile(`(?i)(?:straßenbahn|strassenbahn|bim)\w*\s*:?\s*(?:linien?\s*)?((?:\d{1,2}|[do])\b(?:\s*(?:,|und|&|/|sowie)\s*(?:\d{1,2}|[do])\b)*)`)
	reLineList = regexp.MustCompile(`\bLinien?\s+((?:\d{1,2}|[DO])\b(?:\s*(?:,|und|&|/|sowie)\s*(?:\d{1,2}|[DO])\b)*)`)
	reListItem = regexp.MustCompile(`\b(?:\d{1,2}|[DdOo])\b`)
	reGenericU = regexp.MustCompile(`(?i)\bu-?bahn`)
	reGenericS = regexp.MustCompile(`(?i)\bs-?bahn`)
	reGenericT = regexp.MustCompile(`(?i)straßenbahn|strassenbahn|\bbim\b`)
	// Walking time right after a mention: "(2 Min.)", "in 5 Gehminuten", "zwei Minuten zu Fuß".
	reMinutes     = regexp.MustCompile(`(?i)(\d{1,2}|ein|einer|zwei|drei|vier|fünf|sechs|sieben|acht|neun|zehn|wenigen)\s*(?:-\s*\d{1,2}\s*)?(?:geh)?(?:min\.|minuten|min\b)(\s+mit\b)?`)
	reNextMention = regexp.MustCompile(`(?i)\bU[1-6]\b|\bS\d{1,2}\b|\blinie|u-?bahn|s-?bahn|straßenbahn|strassenbahn|\bbus|[;!?]`)
	reAtDoor      = regexp.MustCompile(`(?i)vor der (?:haus)?tür|ums eck|um die ecke|gegenüber|wenige schritte|direkt an der`)
)

var minuteWords = map[string]int{"ein": 1, "einer": 1, "zwei": 2, "drei": 3, "vier": 4, "fünf": 5, "sechs": 6,
	"sieben": 7, "acht": 8, "neun": 9, "zehn": 10, "wenigen": 3}

// Mentions extracts the U-Bahn, S-Bahn and tram lines a text mentions, with
// a distance estimate. Mentions in the context of buses ("Buslinie 13A mit
// Anbindung an die U3") are skipped, as are lines not found in the stop data.
func Mentions(text string) []Mention {
	var out []Mention
	for line := range strings.SplitSeq(text, "\n") {
		out = append(out, lineMentions(line)...)
	}
	return out
}

func lineMentions(s string) []Mention {
	var out []Mention
	add := func(line string, kind Kind, idx []int) {
		if busContext(s[:idx[0]]) {
			return
		}
		m := Mention{Line: line, Kind: kind, Distance: AssumedDistance, Assumed: true}
		if d, ok := distanceAfter(s[idx[1]:]); ok {
			m.Distance, m.Assumed = d, false
		}
		out = append(out, m)
	}
	covered := func(i int) bool { // part of an already parsed "U-Bahn <500m"
		for _, m := range reModeDist.FindAllStringIndex(s, -1) {
			if i >= m[0] && i < m[1] {
				return true
			}
		}
		return false
	}

	for _, m := range reModeDist.FindAllStringSubmatchIndex(s, -1) {
		d, _ := strconv.Atoi(strings.ReplaceAll(s[m[4]:m[5]], ".", ""))
		out = append(out, Mention{Kind: modeKind(s[m[2]:m[3]]), Distance: float64(d)})
	}
	for _, m := range reULine.FindAllStringSubmatchIndex(s, -1) {
		if line := "U" + s[m[2]:m[3]]; known(line, Subway) {
			add(line, Subway, m)
		}
	}
	for _, m := range reSLine.FindAllStringSubmatchIndex(s, -1) {
		if line := "S" + s[m[2]:m[3]]; known(line, Rail) {
			add(line, Rail, m)
		}
	}
	for _, re := range []*regexp.Regexp{reTramList, reLineList} {
		for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
			for _, it := range reListItem.FindAllStringIndex(s[m[2]:m[3]], -1) {
				line := strings.ToUpper(s[m[2]+it[0] : m[2]+it[1]])
				if known(line, Tram) {
					add(line, Tram, []int{m[0], m[1]})
				}
			}
		}
	}
	for _, g := range []struct {
		re   *regexp.Regexp
		kind Kind
	}{{reGenericU, Subway}, {reGenericS, Rail}, {reGenericT, Tram}} {
		for _, m := range g.re.FindAllStringIndex(s, -1) {
			if !covered(m[0]) {
				add("", g.kind, m)
			}
		}
	}
	return out
}

func known(line string, k Kind) bool {
	kk, ok := LineKind(line)
	return ok && kk == k
}

func modeKind(s string) Kind {
	s = strings.ToLower(s)
	switch {
	case strings.HasPrefix(s, "u"):
		return Subway
	case strings.HasPrefix(s, "st"):
		return Tram
	}
	return Rail
}

// busContext reports whether the text before a mention (same line) talks
// about buses, e.g. "Buslinien 77A und 80B mit Anbindung an U2".
func busContext(before string) bool {
	if i := strings.LastIndexAny(before, ".;"); i >= 0 {
		before = before[i+1:]
	}
	b := strings.ToLower(before)
	return strings.Contains(b, "buslinie") || strings.HasPrefix(strings.TrimSpace(b), "bus")
}

// distanceAfter looks for a walking time shortly after a mention, before
// the next mention of a line or mode.
func distanceAfter(after string) (float64, bool) {
	if len(after) > 50 {
		after = after[:50]
	}
	if loc := reNextMention.FindStringIndex(after); loc != nil {
		after = after[:loc[0]]
	}
	if reAtDoor.MatchString(after) {
		return walkSpeed, true
	}
	m := reMinutes.FindStringSubmatch(after)
	if m == nil || m[2] != "" { // "7 Minuten mit der Straßenbahn" is a ride, not a walk
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		n = minuteWords[strings.ToLower(m[1])]
	}
	if n <= 0 || n > 20 {
		return 0, false
	}
	return float64(n) * walkSpeed, true
}
