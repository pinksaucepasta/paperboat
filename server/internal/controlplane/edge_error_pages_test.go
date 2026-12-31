package controlplane

import (
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

type savedReports struct{ saved chan supportreport.Record }

func (s savedReports) Save(_ context.Context, r supportreport.Record) error { s.saved <- r; return nil }
func (savedReports) Lookup(context.Context, string, string, string, bool) ([]supportreport.Record, error) {
	return nil, nil
}
func (savedReports) Cleanup(context.Context) error { return nil }

// A heartbeat's 5xx error pages become support_reports rows under the references the pages showed, so a visitor's
// reference resolves; 404 pages and malformed entries are skipped and never stand in for another reference.
func TestEdgeErrorPagesAreStoredUnderTheirOwnReferences(t *testing.T) {
	store := savedReports{make(chan supportreport.Record, 8)}
	service, err := supportreport.New(store, supportreport.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	runCtx, stop := context.WithCancel(context.Background())
	defer stop()
	go service.Run(runCtx)
	first, missing := supportreport.NewReference(), supportreport.NewReference()
	ctx := service.Context(context.Background(), supportreport.NewReference())
	recordEdgeErrorPages(ctx, []edgeErrorPage{
		{first, 502}, {"aaa82dd9af95", 502}, {supportreport.NewReference(), 200}, {missing, 404},
	})
	select {
	case record := <-store.saved:
		if record.Reference != first || record.Operation != "http_edge" || record.Code != "edge_error_page" || record.HTTPStatus != 502 {
			t.Fatalf("record = %+v, want 502 for %s", record, first)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("502 edge error page was not stored")
	}
	select {
	case extra := <-store.saved:
		t.Fatalf("a 404 or malformed entry was stored: %+v", extra)
	case <-time.After(300 * time.Millisecond):
	}
}
