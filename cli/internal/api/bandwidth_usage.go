package api

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
	"github.com/pinksaucepasta/paperboat/shared/nativeusage"
)

// NativeUsageReport is an absolute application-byte counter for one authorized stream, UTC minute and observed
// path. The server owns resource attribution.
type NativeUsageReport = nativeusage.Report

func (c *Client) ReportNativeUsage(ctx context.Context, reports []NativeUsageReport, unrecordedBytes, expiredBytes int64, incomplete bool) error {
	return c.doWithHeaders(ctx, http.MethodPost, "/v1/usage/native", nativeusage.Batch{Reports: reports, UnrecordedBytes: unrecordedBytes, ExpiredBytes: expiredBytes, RecordingIncomplete: incomplete}, nil, http.Header{"Idempotency-Key": []string{"operation_" + uuid.NewString()}})
}

// ReportNativeFlows uploads one batch of the host's flow log under the machine proof, as ReportNativeUsage does.
func (c *Client) ReportNativeFlows(ctx context.Context, batch nativeflow.Batch) (nativeflow.Receipt, error) {
	var receipt nativeflow.Receipt
	err := c.doWithHeaders(ctx, http.MethodPost, nativeflow.Path, batch, &receipt, http.Header{"Idempotency-Key": []string{"operation_" + uuid.NewString()}})
	return receipt, err
}
