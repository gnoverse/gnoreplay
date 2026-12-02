package main

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// Report is the subset of gnoreplay's JSON report the server uses.
type Report struct {
	ChainID              string `json:"chain_id"`
	FromHeight           int64  `json:"from_height"`
	ToHeight             int64  `json:"to_height"`
	Blocks               int64  `json:"blocks"`
	Txs                  int64  `json:"txs"`
	FirstAppHashMismatch int64  `json:"first_app_hash_mismatch"`
	MissingResponses     int64  `json:"missing_responses"`
	Diffs                []Diff `json:"diffs"`
	Truncated            bool   `json:"truncated"`
	Timing               struct {
		TotalSeconds float64 `json:"total_seconds"`
	} `json:"timing"`
}

type Diff struct {
	Kind            string   `json:"kind"`
	Height          int64    `json:"height"`
	Index           int      `json:"index"`
	TxHash          string   `json:"tx_hash"`
	Msgs            []string `json:"msgs"`
	AfterDivergence bool     `json:"after_divergence"`
	Detail          string   `json:"detail"`
	Recorded        *Result  `json:"recorded"`
	Replayed        *Result  `json:"replayed"`
}

type Result struct {
	Error   string `json:"error"`
	GasUsed int64  `json:"gas_used"`
}

func readReport(path string) (*Report, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var in io.Reader = f
	// Reports are gzipped once saved; the job dir's copy, and reports saved
	// before that, are not.
	if strings.HasSuffix(path, ".gz") {
		if in, err = gzip.NewReader(f); err != nil {
			return nil, err
		}
	}
	r := &Report{}
	return r, json.NewDecoder(in).Decode(r)
}

// id identifies "the same divergence" across two reports. Block diffs carry
// their height only: the detail (e.g. the app hash) differs between binaries.
func (d Diff) id() string {
	if d.Kind == "block" {
		return fmt.Sprintf("block@%d", d.Height)
	}
	return fmt.Sprintf("%s@%d/%d", d.Kind, d.Height, d.Index)
}

// Classification splits a report's diffs against its base branch's report.
type Classification struct {
	New       []Diff // diverges here, not on the base
	Inherited []Diff // diverges on the base too
	Fixed     []Diff // diverges on the base, not here
	// NoBaseline is set when there was no base report: every diff is New.
	NoBaseline bool
	// Partial is set when either report was truncated, they cover
	// different heights, or a report has heights it could not compare.
	Partial bool
}

func classify(r, base *Report) Classification {
	if base == nil {
		return Classification{New: r.Diffs, NoBaseline: true}
	}
	c := Classification{
		Partial: r.Truncated || base.Truncated || r.ToHeight != base.ToHeight || r.MissingResponses > 0,
	}
	baseIDs := make(map[string]bool, len(base.Diffs))
	for _, d := range base.Diffs {
		baseIDs[d.id()] = true
	}
	ids := make(map[string]bool, len(r.Diffs))
	for _, d := range r.Diffs {
		ids[d.id()] = true
		if baseIDs[d.id()] {
			c.Inherited = append(c.Inherited, d)
		} else {
			c.New = append(c.New, d)
		}
	}
	for _, d := range base.Diffs {
		// A base diff past this report's range is not "fixed", just unchecked.
		if !ids[d.id()] && d.Height <= r.ToHeight {
			c.Fixed = append(c.Fixed, d)
		}
	}
	return c
}

// consensus reports whether a diff would fork the chain (gas-only diffs
// would not, on their own).
func (d Diff) consensus() bool { return d.Kind != "gas" }

// Outcome is what a finished job reports: whether the commit diverges, a
// one-line summary, and the markdown body of the job's page.
type Outcome struct {
	Outcome string // outcomePass or outcomeDiverges
	Summary string
	Body    string
}

// splitConsensus separates the diffs that would fork the chain from gas-only
// ones.
func splitConsensus(ds []Diff) (consensus, gas []Diff) {
	for _, d := range ds {
		if d.consensus() {
			consensus = append(consensus, d)
		} else {
			gas = append(gas, d)
		}
	}
	return consensus, gas
}

// render reports a replay, compared with base's (nil if there was none). A
// PR diverges when it changes a tx result or a block compared to its base; a
// push, when any tx result or block differs from the chain's. Gas-only
// changes pass, with their count in the summary.
func render(job *Job, r *Report, c Classification, reportURL string, base *Job) Outcome {
	newConsensus, newGas := splitConsensus(c.New)
	// What decides the outcome. A PR's divergences that its base has too are
	// the base branch's to fix, so they don't flag the PR. A push is its
	// branch's head: it diverges with any divergence, new or not.
	consensus, gas := newConsensus, newGas
	if job.Event == eventPush {
		consensus, gas = splitConsensus(r.Diffs)
	}

	results := 0
	for _, d := range consensus {
		if d.Kind == "result" {
			results++
		}
	}

	// What the counts are relative to: a PR's base branch, or a push's
	// previous replayed commit, named by its SHA ("inherited from develop"
	// on a push to develop would read as a comparison with itself).
	inherited, fixed := "inherited from `"+job.Branch+"`", "fixed vs `"+job.Branch+"`"
	inheritedSummary := "inherited from " + job.Branch
	if job.Event == eventPush && base != nil {
		inherited, fixed = "already in `"+shortSHA(base.SHA)+"`", "fixed since `"+shortSHA(base.SHA)+"`"
		inheritedSummary = "already in " + shortSHA(base.SHA)
	}

	out := Outcome{Outcome: outcomePass}
	switch {
	case len(consensus) > 0 && results == 0 && r.FirstAppHashMismatch > 0:
		// E.g. a stdlib change: its source is in the state from genesis on.
		out.Outcome = outcomeDiverges
		out.Summary = fmt.Sprintf("Every tx result is the same, but the app hash differs from %s history", r.ChainID)
	case len(newConsensus) > 0:
		out.Outcome = outcomeDiverges
		out.Summary = fmt.Sprintf("%d new divergence(s) from %s history", len(newConsensus), r.ChainID)
	case len(consensus) > 0: // a push whose divergences were all there before
		out.Outcome = outcomeDiverges
		out.Summary = fmt.Sprintf("%d divergence(s) from %s history, none new (all %s)", len(consensus), r.ChainID, inheritedSummary)
	case len(gas) > 0:
		out.Summary = fmt.Sprintf("Same results; %d tx(s) use different gas", len(gas))
	default:
		out.Summary = fmt.Sprintf("%s history replays identically (%d blocks)", r.ChainID, r.Blocks)
		if len(c.Inherited) > 0 {
			out.Summary = fmt.Sprintf("No new divergences (%d %s)", len(c.Inherited), inheritedSummary)
		}
	}
	if r.MissingResponses > 0 {
		if r.MissingResponses >= r.Blocks && len(c.New) == 0 && len(c.Inherited) == 0 {
			out.Summary = fmt.Sprintf("Nothing was compared: %d height(s) had no recorded responses", r.MissingResponses)
		} else {
			out.Summary += fmt.Sprintf("; %d height(s) had no recorded responses", r.MissingResponses)
		}
	}

	var s strings.Builder
	fmt.Fprintf(&s, "**%s**\n\n", out.Summary)
	fmt.Fprintf(&s, "Replayed **%s** heights %d–%d (%d blocks, %d txs) with this commit's binary in %s, comparing each tx against the result recorded on chain.\n\n",
		r.ChainID, r.FromHeight, r.ToHeight, r.Blocks, r.Txs, formatSeconds(r.Timing.TotalSeconds))
	s.WriteString("| | result | gas-only | block |\n|---|---|---|---|\n")
	row := func(name string, ds []Diff) {
		var res, gas, blk int
		for _, d := range ds {
			switch d.Kind {
			case "result":
				res++
			case "gas":
				gas++
			default:
				blk++
			}
		}
		fmt.Fprintf(&s, "| %s | %d | %d | %d |\n", name, res, gas, blk)
	}
	row("**new**", c.New)
	if !c.NoBaseline {
		row(inherited, c.Inherited)
		row(fixed, c.Fixed)
	}
	s.WriteString("\n")
	if job.ReplayNote != "" {
		fmt.Fprintf(&s, "Replayed %s.\n\n", job.ReplayNote)
	}
	switch {
	case base != nil && job.Event == eventPush:
		fmt.Fprintf(&s, "Compared with the previous replayed commit of `%s`, `%s` ([its replay](/jobs/%d)).\n\n", base.Branch, shortSHA(base.SHA), base.ID)
	case base != nil:
		fmt.Fprintf(&s, "Compared with `%s` at commit `%s` ([its replay](/jobs/%d)).\n\n", base.Branch, shortSHA(base.SHA), base.ID)
	}
	if job.BaseSHA != "" && (base == nil || base.SHA != job.BaseSHA) {
		fmt.Fprintf(&s, "The merge base `%s` had no finished replay when this was classified: divergences it already has may show as new here until it is compared again.\n\n",
			shortSHA(job.BaseSHA))
	}
	if r.FirstAppHashMismatch > 0 {
		fmt.Fprintf(&s, "First app hash mismatch at height **%d**; diffs after it are marked *(after divergence)* and may be consequences of earlier ones.\n\n", r.FirstAppHashMismatch)
	}
	if c.NoBaseline && job.Event == eventPullRequest {
		fmt.Fprintf(&s, "No replay of `%s` to compare with: all diffs are listed as new.\n\n", job.Branch)
	}
	if c.Partial {
		s.WriteString("Classification is partial: a report was truncated, covered different heights, or had heights it could not compare.\n\n")
	}
	if r.MissingResponses > 0 {
		fmt.Fprintf(&s, "%d height(s) had no recorded responses to compare and were not checked.\n\n", r.MissingResponses)
	}
	if reportURL != "" {
		fmt.Fprintf(&s, "[Full report (JSON)](%s)\n\n", reportURL)
	}
	s.WriteString("A divergence is not necessarily a bug: intentional behavior changes are expected to be gated by height or shipped through a coordinated upgrade.\n\n")

	// Listed apart, so each heading counts what the summary does.
	writeDiffs(&s, "New divergences", newConsensus)
	writeDiffs(&s, "New gas-only differences", newGas)
	if job.Event == eventPush {
		// They make it diverge, so they are listed too.
		inheritedConsensus, _ := splitConsensus(c.Inherited)
		writeDiffs(&s, "Divergences "+inherited, inheritedConsensus)
	}
	fixedConsensus, fixedGas := splitConsensus(c.Fixed)
	writeDiffs(&s, "Fixed divergences", fixedConsensus)
	writeDiffs(&s, "Fixed gas-only differences", fixedGas)
	out.Body = s.String()
	return out
}

const maxListedDiffs = 50

func writeDiffs(w *strings.Builder, heading string, ds []Diff) {
	if len(ds) == 0 {
		return
	}
	sorted := append([]Diff(nil), ds...)
	sort.SliceStable(sorted, func(i, j int) bool {
		// Root causes first: consensus diffs before divergence, then by height.
		ai, aj := sorted[i].AfterDivergence, sorted[j].AfterDivergence
		if ai != aj {
			return !ai
		}
		if sorted[i].consensus() != sorted[j].consensus() {
			return sorted[i].consensus()
		}
		return sorted[i].Height < sorted[j].Height
	})
	fmt.Fprintf(w, "## %s (%d)\n\n", heading, len(ds))
	for i, d := range sorted {
		if i == maxListedDiffs {
			fmt.Fprintf(w, "…and %d more (see the full report).\n\n", len(sorted)-i)
			break
		}
		fmt.Fprintf(w, "- **%s** at height %d", d.Kind, d.Height)
		if d.Index >= 0 {
			fmt.Fprintf(w, ", tx %d", d.Index)
		}
		if d.TxHash != "" {
			fmt.Fprintf(w, " `%s`", d.TxHash)
		}
		if d.AfterDivergence {
			w.WriteString(" *(after divergence)*")
		}
		w.WriteString("\n")
		if len(d.Msgs) > 0 {
			spans := make([]string, len(d.Msgs))
			for i, m := range d.Msgs {
				spans[i] = codeSpan(m)
			}
			fmt.Fprintf(w, "  - msgs: %s\n", strings.Join(spans, ", "))
		}
		if d.Detail != "" {
			fmt.Fprintf(w, "  - %s\n", mdText(oneLine(d.Detail)))
		}
		if d.Kind == "result" && d.Recorded != nil && d.Replayed != nil {
			fmt.Fprintf(w, "  - recorded: %s\n  - replayed: %s\n", describeResult(d.Recorded), describeResult(d.Replayed))
		}
	}
	w.WriteString("\n")
}

func describeResult(r *Result) string {
	if r.Error == "" {
		return fmt.Sprintf("ok (gas %d)", r.GasUsed)
	}
	return fmt.Sprintf("%s (gas %d)", codeSpan(truncateStr(oneLine(r.Error), 300)), r.GasUsed)
}

// mdText escapes s for use as markdown text: the report carries text from the
// code under test, which must not become links, images, code or emphasis on a
// page. Every ASCII punctuation character is backslash-escaped, which markdown
// renders literally.
func mdText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x80 && strings.ContainsRune(mdPunct, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

const mdPunct = "!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~"

// codeSpan wraps s in a markdown code span, with a delimiter longer than any
// backtick run in s: a backtick in s cannot end the span early and start
// markdown after it.
func codeSpan(s string) string {
	d := strings.Repeat("`", longestBacktickRun(s)+1)
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") || strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") {
		s = " " + s + " "
	}
	return d + s + d
}

// mdFence returns a code fence a backtick run in s cannot close early.
func mdFence(s string) string {
	return strings.Repeat("`", max(3, longestBacktickRun(s)+1))
}

func longestBacktickRun(s string) (longest int) {
	run := 0
	for _, r := range s {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
			continue
		}
		run = 0
	}
	return longest
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func formatSeconds(s float64) string {
	if s < 120 {
		return fmt.Sprintf("%.0fs", s)
	}
	return fmt.Sprintf("%.0fm", s/60)
}
