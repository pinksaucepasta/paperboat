package machineevents

import (
	"testing"
	"time"
)

func TestCacheForgetsWhatChangedWhileItWasRead(t *testing.T) {
	hub := NewHub(nil, nil)
	c := NewCache[int](hub, time.Hour)
	has := func(id string, want int) bool { v, ok := c.Get(id); return ok && v == want }
	c.Begin("a", "key")(1)
	if has("a", 1) {
		t.Fatal("a value was kept although nothing listens")
	}
	c.reset(true)
	c.Begin("a", "key", "other")(1)
	if !has("a", 1) {
		t.Fatal("the value was not kept")
	}
	c.drop("unrelated")
	if !has("a", 1) {
		t.Fatal("an unrelated notification dropped it")
	}
	store := c.Begin("a", "key")
	if has("a", 1) {
		t.Fatal("the old value is served while a new one is read")
	}
	c.drop("key")
	store(2)
	if has("a", 2) {
		t.Fatal("a value read before the change was kept")
	}
	c.Begin("a", "key")(3)
	c.reset(false)
	if has("a", 3) {
		t.Fatal("a lost LISTEN session left a value")
	}
	c.reset(true)
	if has("a", 3) {
		t.Fatal("a new LISTEN session brought an old value back")
	}
	c.Begin("a", "key")(4)
	c.expire(time.Now().Add(time.Hour))
	if has("a", 4) || len(c.byKey) != 0 {
		t.Fatal("an old value was not forgotten")
	}
}
