// Package recipeenv is P8's (contract A7, B8). This stub lets P3's `pb daemon __userdir machine-proof` compile;
// removed at integration.
package recipeenv

import (
	"errors"
	"io"
)

// UserSideMachineProof reads paperboatd's request on stdin and returns the machine proof signed with the identity in
// user/ (P8).
func UserSideMachineProof(io.Reader) ([]byte, error) {
	return nil, errors.New("recipeenv: machine proof is not implemented yet (l9-p8)")
}
