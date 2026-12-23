package admission

import (
	"strconv"
	"testing"
	"time"
)

func TestKeptAnswersEndAndAreBounded(t *testing.T) {
	var kept Kept[int]
	kept.Put("live", 1, time.Now().Add(10*time.Second))
	kept.Put("ending", 2, time.Now().Add(keptMargin/2))
	if v, ok := kept.Get("live"); !ok || v != 1 {
		t.Fatal("a live answer was not kept")
	}
	if _, ok := kept.Get("ending"); ok {
		t.Fatal("an answer about to expire was used")
	}
	kept.Drop("live")
	if _, ok := kept.Get("live"); ok {
		t.Fatal("a dropped answer was used")
	}
	for i := range maximumKept {
		kept.Put(strconv.Itoa(i), i, time.Now().Add(time.Minute))
	}
	if _, ok := kept.Get(strconv.Itoa(maximumKept - 1)); !ok || len(kept.answers) > maximumKept {
		t.Fatalf("an expired answer kept a new one out, or %d answers are held", len(kept.answers))
	}
	kept.Put("one too many", 0, time.Now().Add(time.Minute))
	if _, ok := kept.Get("one too many"); ok || len(kept.answers) != maximumKept {
		t.Fatalf("%d answers held", len(kept.answers))
	}
}
