package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClassify(t *testing.T) {
	base := &Report{ToHeight: 100, Diffs: []Diff{
		{Kind: "result", Height: 10, Index: 0}, // still diverges on the PR
		{Kind: "gas", Height: 20, Index: 1},    // fixed by the PR
		{Kind: "block", Height: 10, Index: -1, Detail: "app hash AA"},
	}}
	pr := &Report{ToHeight: 100, Diffs: []Diff{
		{Kind: "result", Height: 10, Index: 0},
		{Kind: "block", Height: 10, Index: -1, Detail: "app hash BB"}, // same divergence, other hash
		{Kind: "result", Height: 50, Index: 2},                        // new
	}}

	c := classify(pr, base)
	assert.False(t, c.NoBaseline)
	assert.False(t, c.Partial)
	assert.Equal(t, []Diff{pr.Diffs[2]}, c.New)
	assert.Equal(t, []Diff{pr.Diffs[0], pr.Diffs[1]}, c.Inherited)
	assert.Equal(t, []Diff{base.Diffs[1]}, c.Fixed)

	// A base diff beyond the PR's replayed range is unchecked, not fixed.
	short := &Report{ToHeight: 15, Diffs: []Diff{{Kind: "result", Height: 10, Index: 0}, {Kind: "block", Height: 10, Index: -1}}}
	c = classify(short, base)
	assert.True(t, c.Partial)
	assert.Empty(t, c.Fixed)
	assert.Empty(t, c.New)

	c = classify(pr, nil)
	assert.True(t, c.NoBaseline)
	assert.Equal(t, pr.Diffs, c.New)
}

func TestRender(t *testing.T) {
	job := &Job{Event: eventPullRequest, Branch: "master"}
	clean := &Report{ChainID: "gnoland-1", FromHeight: 1, ToHeight: 100, Blocks: 100, Txs: 5}

	baseJob := &Job{ID: 4, Branch: "master", SHA: "87f0357fe2b373476bb92a26d59833402b9916d3"}
	out := render(job, clean, classify(clean, clean), "", baseJob)
	assert.Equal(t, outcomePass, out.Outcome)
	assert.Contains(t, out.Summary, "replays identically")
	assert.Contains(t, out.Body, "Compared with `master` at commit `87f0357fe` ([its replay](/jobs/4))")

	// Gas-only changes don't count as diverging, but are reported.
	gasOnly := &Report{ChainID: "gnoland-1", ToHeight: 100, Diffs: []Diff{{Kind: "gas", Height: 3, Index: 0, Detail: "gas_used 1 -> 2"}}}
	out = render(job, gasOnly, classify(gasOnly, clean), "", nil)
	assert.Equal(t, outcomePass, out.Outcome)
	assert.Contains(t, out.Summary, "1 tx(s) use different gas")
	assert.Contains(t, out.Body, "gas\\_used 1 \\-\\> 2")
	assert.NotContains(t, out.Body, "Compared with")

	// Divergences and gas-only differences are listed apart: each heading
	// counts what the summary does.
	mixed := &Report{ChainID: "gnoland-1", ToHeight: 100, Diffs: []Diff{
		{Kind: "gas", Height: 2, Index: 0},
		{Kind: "result", Height: 3, Index: 0},
		{Kind: "gas", Height: 4, Index: 0},
		{Kind: "block", Height: 5, Index: -1},
	}}
	out = render(job, mixed, classify(mixed, clean), "", nil)
	assert.Contains(t, out.Summary, "2 new divergence(s)")
	assert.Contains(t, out.Body, "## New divergences (2)")
	assert.Contains(t, out.Body, "## New gas-only differences (2)")

	// Same tx results, other state (e.g. a stdlib change): still diverges.
	appHash := &Report{ChainID: "gnoland-1", ToHeight: 100, FirstAppHashMismatch: 1, Diffs: []Diff{{Kind: "block", Height: 1, Index: -1}}}
	out = render(job, appHash, classify(appHash, clean), "", nil)
	assert.Equal(t, outcomeDiverges, out.Outcome)
	assert.Equal(t, "Every tx result is the same, but the app hash differs from gnoland-1 history", out.Summary)

	broken := &Report{ChainID: "gnoland-1", ToHeight: 100, FirstAppHashMismatch: 7, Diffs: []Diff{
		{Kind: "result", Height: 9, Index: 0, AfterDivergence: true},
		{
			Kind: "result", Height: 7, Index: 1, TxHash: "ABCD", Msgs: []string{"vm/exec gno.land/r/x.F"},
			Recorded: &Result{GasUsed: 10}, Replayed: &Result{Error: "vm.VMError: boom\nstack", GasUsed: 12},
		},
	}}
	out = render(job, broken, classify(broken, clean), "https://replay.example/reports/1", nil)
	assert.Equal(t, outcomeDiverges, out.Outcome)
	assert.Contains(t, out.Summary, "2 new divergence(s) from gnoland-1 history")
	assert.Contains(t, out.Body, "First app hash mismatch at height **7**")
	assert.Contains(t, out.Body, "https://replay.example/reports/1")
	// Root causes are listed before diffs after the divergence.
	assert.Less(t, indexOf(out.Body, "height 7"), indexOf(out.Body, "height 9"))
	assert.Contains(t, out.Body, "`vm.VMError: boom stack` (gas 12)")

	// Inherited-only divergences don't flag the PR.
	out = render(job, broken, classify(broken, broken), "", nil)
	assert.Equal(t, outcomePass, out.Outcome)
	assert.Contains(t, out.Summary, "2 inherited from master")
	assert.Contains(t, out.Body, "| inherited from `master` |")

	// A push is compared with its branch's previous replayed commit, not
	// with "master": the page names that commit. Unlike a PR, it diverges
	// with divergences that commit had too: it is the branch's head.
	push := &Job{Event: eventPush, Branch: "master"}
	out = render(push, broken, classify(broken, broken), "", baseJob)
	assert.Equal(t, outcomeDiverges, out.Outcome)
	assert.Equal(t, "2 divergence(s) from gnoland-1 history, none new (all already in 87f0357fe)", out.Summary)
	assert.Contains(t, out.Body, "| already in `87f0357fe` | 2 | 0 | 0 |")
	assert.Contains(t, out.Body, "| fixed since `87f0357fe` |")
	assert.Contains(t, out.Body, "Compared with the previous replayed commit of `master`, `87f0357fe` ([its replay](/jobs/4))")
	assert.Contains(t, out.Body, "## Divergences already in `87f0357fe` (2)")
	assert.NotContains(t, out.Body, "inherited from")

	// Gas-only differences a push had before still pass, and are counted.
	out = render(push, gasOnly, classify(gasOnly, gasOnly), "", baseJob)
	assert.Equal(t, outcomePass, out.Outcome)
	assert.Equal(t, "Same results; 1 tx(s) use different gas", out.Summary)

	// An app-hash-only divergence a push had before still diverges.
	out = render(push, appHash, classify(appHash, appHash), "", baseJob)
	assert.Equal(t, outcomeDiverges, out.Outcome)
	assert.Equal(t, "Every tx result is the same, but the app hash differs from gnoland-1 history", out.Summary)

	// A replay that stopped at a block, or only changed validator updates,
	// has no result diff and no app hash mismatch: it is not the benign
	// app-hash-only shape.
	stopped := &Report{ChainID: "gnoland-1", ToHeight: 3, Blocks: 1, Txs: 2, Diffs: []Diff{
		{Kind: "block", Height: 2, Index: -1, Detail: "block not applied: panic: boom"},
	}}
	out = render(job, stopped, classify(stopped, clean), "", nil)
	assert.Equal(t, outcomeDiverges, out.Outcome)
	assert.Contains(t, out.Summary, "1 new divergence(s)")
	assert.NotContains(t, out.Summary, "app hash")

	// Report text is escaped: it comes from the code under test and must not
	// become markdown on the page.
	hostile := &Report{ChainID: "gnoland-1", ToHeight: 5, Blocks: 2, Txs: 2, Diffs: []Diff{{
		Kind: "block", Height: 3, Index: -1,
		Detail: "block not applied: panic: boom\n[click](https://evil.example/)\n![p](https://evil.example/x.png)",
	}}}
	out = render(job, hostile, classify(hostile, clean), "", nil)
	assert.NotContains(t, out.Body, "](https://evil.example")
	assert.NotContains(t, out.Body, "![p](https://evil")

	// Heights with no recorded responses are not compared: the summary says
	// so instead of claiming the history replays identically.
	unchecked := &Report{ChainID: "gnoland-1", ToHeight: 5, Blocks: 5, Txs: 2, MissingResponses: 5}
	out = render(job, unchecked, classify(unchecked, clean), "", nil)
	assert.Equal(t, outcomePass, out.Outcome)
	assert.Contains(t, out.Summary, "Nothing was compared: 5 height(s) had no recorded responses")
	assert.Contains(t, out.Body, "5 height(s) had no recorded responses to compare")
	assert.True(t, classify(unchecked, clean).Partial)

	partly := &Report{ChainID: "gnoland-1", ToHeight: 5, Blocks: 5, Txs: 2, MissingResponses: 2}
	out = render(job, partly, classify(partly, clean), "", nil)
	assert.Contains(t, out.Summary, "replays identically")
	assert.Contains(t, out.Summary, "2 height(s) had no recorded responses")
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
