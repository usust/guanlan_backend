package competition

import (
	"reflect"
	"testing"
)

func TestTaxonomyPlacementKeepsBranchesAndSiblingOrder(t *testing.T) {
	s, ctx := setup(t)
	for _, pair := range [][2]string{{"A", ""}, {"B", ""}, {"C", ""}, {"child", "B"}} {
		if err := s.SetKnowledge(ctx, "admin", pair[0], pair[1], true); err != nil {
			t.Fatal(err)
		}
	}
	place := func(source, target, placement string) error {
		return s.PlaceTaxonomy(ctx, "admin", "tag", TaxonomyPlacement{source, target, placement})
	}
	if err := place("C", "A", "before"); err != nil {
		t.Fatal(err)
	}
	if err := place("B", "C", "inside"); err != nil {
		t.Fatal(err)
	}
	if err := place("C", "child", "after"); err == nil {
		t.Fatal("accepted a cycle")
	}
	if err := place("C", "missing", "before"); err == nil {
		t.Fatal("accepted a missing anchor")
	}
	check := func(want map[string][]string) {
		t.Helper()
		points, err := s.KnowledgePoints(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string][]string{}
		for _, point := range points {
			got[point.Parent] = append(got[point.Parent], point.Name)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v; want %v", got, want)
		}
	}
	check(map[string][]string{"": {"C", "A"}, "C": {"B"}, "B": {"child"}})
	if err := place("B", "", "inside"); err != nil {
		t.Fatal(err)
	}
	if err := place("B", "A", "before"); err != nil {
		t.Fatal(err)
	}
	if err := place("B", "A", "before"); err != nil {
		t.Fatal(err)
	}
	check(map[string][]string{"": {"C", "B", "A"}, "B": {"child"}})
}
