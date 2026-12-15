package engine

import (
	"testing"

	"github.com/stanlrt/spindle/internal/graph"
)

// The recommended option of human/fix-waves: the first wave when the last
// wave changed an open finding, else the first non-wave option, since another
// wave may not help after an unchanged one. A red gate recommends abandon.
func TestFixWavesRecommendation(t *testing.T) {
	cases := []struct {
		name      string
		gate      bool
		unchanged bool
		want      string
	}{
		{"changed wave recommends wave", false, false, graph.ActionWave},
		{"unchanged wave recommends stop", false, true, graph.ActionStop},
		{"unchanged wave with red gate recommends abandon", true, true, graph.ActionAbandon},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q := engineQuestion("human/fix-waves", graph.FixWavesActions(c.gate), c.unchanged)
			var got []string
			for _, o := range q.Options {
				if o.Recommended {
					got = append(got, o.Action)
				}
			}
			if len(got) != 1 || got[0] != c.want {
				t.Errorf("recommended %v, want [%s]", got, c.want)
			}
		})
	}
}
