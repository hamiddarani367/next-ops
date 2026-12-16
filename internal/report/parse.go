package report

import (
	"regexp"
	"strings"
)

type Finding struct {
	What      string `json:"what"`
	Source    string `json:"source,omitempty"`
	Tool      string `json:"tool"`
	Input     string `json:"input,omitempty"`
	Result    string `json:"result"`
	Relevance string `json:"relevance"`
}

type Report struct {
	Summary       string    `json:"summary"`
	Findings      []Finding `json:"findings"`
	RootCause     string    `json:"root_cause"`
	Confidence    string    `json:"confidence"`
	OpenQuestions []string  `json:"open_questions"`
	Raw           string    `json:"-"`
}

var (
	headingRe = regexp.MustCompile(`^##\s+(.+)$`)
	labelRe   = regexp.MustCompile(`^(?:[-\d]+\.?\s*)?\*\*(\w+)\*\*:\s*(.*)$`)
	bulletRe  = regexp.MustCompile(`^\d+\.\s*`)
)

// Parse converts a normalized investigator report (with ## headings
// and **Label**: fields) into a structured Report. Missing sections
// produce empty fields, never errors.
func Parse(raw string) *Report {
	r := &Report{Raw: raw}

	sections := splitSections(raw)

	r.Summary = sections["summary"]
	r.OpenQuestions = parseList(sections["open questions"])

	if rc, ok := sections["root cause"]; ok {
		r.RootCause, r.Confidence = parseRootCause(rc)
	}

	if f, ok := sections["findings"]; ok {
		r.Findings = parseFindings(f)
	}

	return r
}

// splitSections walks the report line by line and buckets lines under
// their ## heading. Replaces a regex-with-lookahead approach that RE2
// does not support.
func splitSections(s string) map[string]string {
	sections := map[string][]string{}
	current := ""
	for _, line := range strings.Split(s, "\n") {
		if m := headingRe.FindStringSubmatch(line); m != nil {
			current = strings.ToLower(strings.TrimSpace(m[1]))
			if _, ok := sections[current]; !ok {
				sections[current] = nil
			}
			continue
		}
		if current != "" {
			sections[current] = append(sections[current], line)
		}
	}

	out := make(map[string]string, len(sections))
	for k, lines := range sections {
		out[k] = strings.TrimSpace(strings.Join(lines, "\n"))
	}
	return out
}

func parseRootCause(s string) (string, string) {
	conf := ""
	lower := strings.ToLower(s)
	if i := strings.Index(lower, "confidence:"); i >= 0 {
		confPart := strings.TrimSpace(s[i+len("confidence:"):])
		for _, sep := range []string{".", ",", " ", "\n"} {
			if j := strings.Index(confPart, sep); j > 0 {
				confPart = confPart[:j]
				break
			}
		}
		conf = strings.ToLower(strings.TrimSpace(confPart))
		s = strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s), conf
}

func parseList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		line = strings.TrimPrefix(line, "- ")
		line = bulletRe.ReplaceAllString(line, "")
		if line == "" || strings.EqualFold(line, "None") {
			continue
		}
		out = append(out, line)
	}
	return out
}

// parseFindings walks the findings block line by line. A new finding
// starts at each "**What**:" line.
func parseFindings(s string) []Finding {
	var out []Finding
	var cur *Finding

	flush := func() {
		if cur != nil && cur.What != "" {
			out = append(out, *cur)
		}
		cur = nil
	}

	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		m := labelRe.FindStringSubmatch(trimmed)
		if m == nil {
			if cur != nil {
				appendContinuation(cur, trimmed)
			}
			continue
		}

		key := strings.ToLower(m[1])
		val := strings.TrimSpace(m[2])

		if key == "what" {
			flush()
			cur = &Finding{What: val}
			continue
		}

		if cur == nil {
			continue
		}

		switch key {
		case "source":
			cur.Source = val
		case "tool":
			cur.Tool = val
		case "query", "input":
			cur.Input = val
		case "result":
			cur.Result = val
		case "relevance":
			cur.Relevance = val
		}
	}

	flush()
	return out
}

func appendContinuation(f *Finding, line string) {
	switch {
	case f.Relevance != "":
		f.Relevance += " " + line
	case f.Result != "":
		f.Result += " " + line
	case f.Input != "":
		f.Input += " " + line
	case f.Tool != "":
		f.Tool += " " + line
	case f.Source != "":
		f.Source += " " + line
	default:
		f.What += " " + line
	}
}
