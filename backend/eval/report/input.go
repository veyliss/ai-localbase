package report

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"

	"ai-localbase/eval/offline"
)

// EvaluationInputFingerprint identifies the cases and evidence used to score a run.
// For real fixture runs, pass the stable scoring inputs produced by preflight.
func EvaluationInputFingerprint(dataset *offline.Dataset, manifest *offline.FixtureManifest, threshold float64) string {
	if dataset == nil || len(dataset.Cases) == 0 {
		return ""
	}
	type fixtureDocument struct {
		Key, Format, SHA256 string
	}
	input := struct {
		Cases          []offline.GroundTruthCase
		Threshold      float64
		FixtureVersion string
		FixtureCases   []offline.FixtureCase
		Documents      []fixtureDocument
	}{
		Cases:     append([]offline.GroundTruthCase(nil), dataset.Cases...),
		Threshold: offline.NormalizeHitThreshold(threshold),
	}
	activeCases := make(map[string]struct{}, len(input.Cases))
	for index := range input.Cases {
		item := &input.Cases[index]
		item.Notes, item.Difficulty, item.ReviewStatus, item.Disabled = "", "", "", false
		activeCases[item.ID] = struct{}{}
	}
	sort.Slice(input.Cases, func(i, j int) bool { return input.Cases[i].ID < input.Cases[j].ID })
	if manifest != nil {
		input.FixtureVersion = manifest.Version
		for _, item := range manifest.Cases {
			if _, active := activeCases[item.ID]; active {
				input.FixtureCases = append(input.FixtureCases, item)
			}
		}
		sort.Slice(input.FixtureCases, func(i, j int) bool { return input.FixtureCases[i].ID < input.FixtureCases[j].ID })
		for _, doc := range manifest.Documents {
			format := strings.ToLower(strings.TrimSpace(doc.Format))
			if format == "" {
				format = strings.TrimPrefix(strings.ToLower(filepath.Ext(doc.Path)), ".")
			}
			if format == "md" {
				format = "markdown"
			}
			input.Documents = append(input.Documents, fixtureDocument{doc.DocumentKey, format, strings.ToLower(doc.SHA256)})
		}
		sort.Slice(input.Documents, func(i, j int) bool { return input.Documents[i].Key < input.Documents[j].Key })
	}
	data, err := json.Marshal(input)
	if err != nil {
		return ""
	}
	hash := sha256.Sum256(data)
	return "eval-input-v2:" + hex.EncodeToString(hash[:])
}
