package adminapi

import (
	"context"
	"encoding/json"

	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

// Failures is paperboatd's recorded warnings and errors, the machine guard's among them, for the login user's bug report.
func Failures(ctx context.Context) (procdiag.Answer, error) {
	response, err := Call(ctx, Request{Op: OpFailures})
	if err != nil {
		return procdiag.Answer{}, err
	}
	var answer procdiag.Answer
	return answer, json.Unmarshal(response.Result, &answer)
}
