package report

import (
	"strings"
	"testing"

	"ai-localbase/eval/offline"
)

func TestEvaluationInputFingerprintPreservesEffectiveScoringInputs(t *testing.T) {
	newInput := func() (*offline.Dataset, *offline.FixtureManifest) {
		return &offline.Dataset{Cases: []offline.GroundTruthCase{
				{ID: "first", Question: "合成问题一", Answer: "合成答案", AnswerType: "extractive", AnswerSnippets: []string{"答案"}, History: []offline.ConversationTurn{
					{Role: "user", Content: "合成范围"}, {Role: "assistant", Content: "合成记录"},
				}},
				{ID: "second", Question: "合成问题二", Answer: "合成答案", AnswerType: "extractive"},
			}}, &offline.FixtureManifest{
				Version:   "synthetic-v1",
				Documents: []offline.FixtureDocument{{DocumentKey: "sample", Format: "markdown", SHA256: strings.Repeat("a", 64)}},
				Cases:     []offline.FixtureCase{{ID: "first", DocumentKey: "sample", Section: "facts", Evidence: []offline.FixtureEvidence{{Quote: "合成答案"}}}},
			}
	}
	dataset, manifest := newInput()
	baseline := EvaluationInputFingerprint(dataset, manifest, 0.5)
	if !strings.HasPrefix(baseline, "eval-input-v2:") || len(baseline) != len("eval-input-v2:")+64 {
		t.Fatal("expected a versioned digest without any raw input")
	}
	for _, tc := range []struct {
		name   string
		mutate func(*offline.Dataset, *offline.FixtureManifest)
		same   bool
	}{
		{"run order", func(d *offline.Dataset, _ *offline.FixtureManifest) { d.Cases[0], d.Cases[1] = d.Cases[1], d.Cases[0] }, true},
		{"fixture path and review metadata", func(d *offline.Dataset, m *offline.FixtureManifest) {
			d.Cases[0].Notes = "新的审核备注"
			m.Documents[0].Path = "copied/facts.md"
		}, true},
		{"case replaced", func(d *offline.Dataset, _ *offline.FixtureManifest) { d.Cases[1].ID = "third" }, false},
		{"question edited", func(d *offline.Dataset, _ *offline.FixtureManifest) { d.Cases[0].Question = "新问题" }, false},
		{"answer edited", func(d *offline.Dataset, _ *offline.FixtureManifest) { d.Cases[0].Answer = "新答案" }, false},
		{"history reordered", func(d *offline.Dataset, _ *offline.FixtureManifest) {
			d.Cases[0].History[0], d.Cases[0].History[1] = d.Cases[0].History[1], d.Cases[0].History[0]
		}, false},
		{"gold span added", func(d *offline.Dataset, _ *offline.FixtureManifest) {
			d.Cases[1].EvidenceSpans = []offline.EvidenceSpan{{DocumentID: "doc", CharEnd: 2}}
		}, false},
		{"fixture content changed", func(_ *offline.Dataset, m *offline.FixtureManifest) { m.Documents[0].SHA256 = strings.Repeat("b", 64) }, false},
		{"fixture evidence changed", func(_ *offline.Dataset, m *offline.FixtureManifest) {
			m.Cases[0].Evidence[0].Quote = "另一段合成证据"
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, m := newInput()
			tc.mutate(d, m)
			if got := EvaluationInputFingerprint(d, m, 0.5); (got == baseline) != tc.same {
				t.Fatalf("fingerprint equality = %v, want %v", got == baseline, tc.same)
			}
		})
	}
	if EvaluationInputFingerprint(dataset, manifest, 0) != baseline || EvaluationInputFingerprint(dataset, manifest, 0.8) == baseline {
		t.Fatal("fingerprint must include the effective hit threshold")
	}
}
