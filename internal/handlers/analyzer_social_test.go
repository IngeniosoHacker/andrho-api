package handlers

import (
	"strings"
	"testing"

	"github.com/IngeniosoHacker/andrho-api/internal/afford"
	"github.com/IngeniosoHacker/andrho-api/internal/analyzer"
	"github.com/IngeniosoHacker/andrho-api/internal/plans"
)

// socialFloor moves a social seller off a plan without Facebook and
// Instagram when it can stretch to the first plan that has them.
func TestSocialFloor(t *testing.T) {
	var noSocial, firstSocial plans.Plan
	for _, p := range plans.All() {
		if !p.Caps.Social && noSocial.ID == "" {
			noSocial = p
		}
		if p.Caps.Social && firstSocial.ID == "" {
			firstSocial = p
		}
	}
	if noSocial.ID == "" || firstSocial.ID == "" {
		t.Skip("catalog has no plan without Social")
	}
	odds := func(p float64) afford.Result {
		return afford.Result{Plans: []afford.PlanOdds{{ID: noSocial.ID, PStretch: 1}, {ID: firstSocial.ID, PStretch: p}}}
	}
	pkgs := func() *analyzer.Result {
		r := &analyzer.Result{Packages: []analyzer.Package{{Plan: analyzer.Plan{Key: noSocial.ID}}, {Plan: analyzer.Plan{Key: firstSocial.ID}}}}
		r.Recommend(noSocial.ID)
		return r
	}

	r := pkgs()
	socialFloor(r, odds(0.6), true)
	if r.Recommended != firstSocial.ID || !strings.Contains(r.AffordReason, firstSocial.Name) {
		t.Errorf("can stretch: got %q (%q), want %q", r.Recommended, r.AffordReason, firstSocial.ID)
	}

	r = pkgs()
	socialFloor(r, odds(0.2), true)
	if r.Recommended != noSocial.ID || !strings.Contains(r.AffordReason, "empiezan en "+firstSocial.Name) {
		t.Errorf("can't stretch: got %q (%q)", r.Recommended, r.AffordReason)
	}

	r = pkgs()
	socialFloor(r, odds(1), false)
	if r.Recommended != noSocial.ID || r.AffordReason != "" {
		t.Errorf("not a social seller: got %q (%q)", r.Recommended, r.AffordReason)
	}
}
