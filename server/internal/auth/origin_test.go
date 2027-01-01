package auth

import (
	"errors"
	"testing"
)

func TestOriginColumns(t *testing.T) {
	for _, o := range []Origin{ByPerson(), ByAPIToken("t"), ByRecipe("r")} {
		kind, token, recipe, err := o.Columns()
		if err != nil || StoredOrigin(kind, token, recipe) != o {
			t.Errorf("%+v does not survive storing: %v", o, err)
		}
	}
	for _, o := range []Origin{{}, ByAPIToken(""), ByRecipe(""), {kind: "person", id: "x"}, {kind: "other", id: "x"}} {
		if _, _, _, err := o.Columns(); !errors.Is(err, ErrNoOrigin) || !o.Restricted() {
			t.Errorf("%+v = %v, want it refused", o, err)
		}
	}
}
