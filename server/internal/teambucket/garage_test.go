package teambucket

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/diagnosticuploads"
	"github.com/pinksaucepasta/paperboat/server/internal/ownstorage"
	"github.com/pinksaucepasta/paperboat/server/internal/publicdial"
	shared "github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// Against a real Garage (tools/ci/job.sh starts one and requires this test to pass): the links our code signs upload
// exactly the bytes they were signed for. Garage ignores If-None-Match on uploads, so the signed checksum is what keeps
// a second upload from changing a stored object. Once straight to the address, once as pbh runs it: a public name in the
// links and the internal address for the server's own calls.
func TestGarageSignedUploads(t *testing.T) {
	address := os.Getenv("PAPERBOAT_TEST_GARAGE_ADDRESS")
	if address == "" {
		t.Skip("tools/ci/job.sh sets PAPERBOAT_TEST_GARAGE_ADDRESS")
	}
	for name, via := range map[string]struct{ endpoint, internal string }{
		"direct":           {"http://" + address, ""},
		"internal address": {"https://files.example.test", address},
	} {
		t.Run(name, func(t *testing.T) { garageUploads(t, via.endpoint, via.internal) })
	}
}

func garageUploads(t *testing.T, endpoint, internal string) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	place := garagePlace(t)
	place.Endpoint, place.InternalAddress = endpoint, internal
	// Only this client rewrites the public name to the address: it stands in for the server, and for a machine whose
	// DNS answers the name.
	client := ownstorage.Client(endpoint, internal, 30*time.Second)
	store, err := OpenServer(ctx, place, client, "garage-"+uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	support, err := diagnosticuploads.NewS3ObjectStore(ctx, place, client)
	if err != nil {
		t.Fatal(err)
	}

	original, other := []byte("paperboat garage original bytes 0001"), []byte("paperboat garage replaced bytes 0002")
	digest, otherDigest := sha256.Sum256(original), sha256.Sum256(other)
	if len(original) != len(other) {
		t.Fatal("the two bodies must have the same length")
	}
	segmentKey, err := shared.RecordingSegmentKey(store.Config().Prefix, "rec_"+uuid.NewString(), 0)
	if err != nil {
		t.Fatal(err)
	}
	segment, err := store.PresignPut(ctx, segmentKey, int64(len(original)), hex.EncodeToString(digest[:]), 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	supportKey := "diagnostics/diag_" + strings.ReplaceAll(uuid.NewString(), "-", "") + "/" + strings.ReplaceAll(uuid.NewString(), "-", "") + ".zip"
	bundle, err := support.AuthorizePut(ctx, supportKey, int64(len(original)), digest, time.Now().Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	// A second object to try to copy over the first through its upload link.
	otherKey := "copy-source-" + uuid.NewString()
	if _, err := store.client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(place.Bucket), Key: &otherKey, Body: bytes.NewReader(other), ContentLength: aws.Int64(int64(len(other)))}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Delete(context.Background(), otherKey) })

	for kind, link := range map[string]struct {
		key, url string
		headers  map[string]string
	}{
		"recording segment": {segmentKey, segment.URL, segment.Headers},
		"support bundle":    {supportKey, bundle.URL, bundle.Headers},
	} {
		t.Cleanup(func() { _ = store.Delete(context.Background(), link.key) })
		signed, err := url.Parse(link.url)
		if err != nil {
			t.Fatal(err)
		}
		// The checksum is a signed header, not a query parameter Garage might not read.
		checksumHeader := ""
		for name := range link.headers {
			if strings.EqualFold(name, "x-amz-checksum-sha256") {
				checksumHeader = name
			}
		}
		if checksumHeader == "" || !strings.Contains(";"+signed.Query().Get("X-Amz-SignedHeaders")+";", ";x-amz-checksum-sha256;") {
			t.Fatalf("%s: the checksum is not a signed header: %v %s", kind, link.headers, signed.RawQuery)
		}
		put := func(body []byte, change func(http.Header)) (int, string) {
			t.Helper()
			request, err := http.NewRequestWithContext(ctx, http.MethodPut, link.url, bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			request.ContentLength = int64(len(body))
			for name, value := range link.headers {
				if !strings.EqualFold(name, "content-length") {
					request.Header.Set(name, value)
				}
			}
			if change != nil {
				change(request.Header)
			}
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			answer, _ := io.ReadAll(io.LimitReader(response.Body, 2048))
			return response.StatusCode, string(answer)
		}
		unchanged := func(after string) {
			t.Helper()
			got, err := store.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(place.Bucket), Key: &link.key})
			if err != nil {
				t.Fatalf("%s after %s: %v", kind, after, err)
			}
			defer got.Body.Close()
			if body, err := io.ReadAll(io.LimitReader(got.Body, 1024)); err != nil || !bytes.Equal(body, original) {
				t.Fatalf("SECURITY %s: %s changed the stored object to %q (%v)", kind, after, body, err)
			}
		}

		if status, answer := put(original, nil); status/100 != 2 {
			t.Fatalf("%s: the upload = %d %s", kind, status, answer)
		}
		head, err := store.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(place.Bucket), Key: &link.key, ChecksumMode: types.ChecksumModeEnabled})
		if err != nil || aws.ToString(head.ChecksumSHA256) != base64.StdEncoding.EncodeToString(digest[:]) {
			t.Fatalf("%s: HEAD checksum = %v, %v", kind, head, err)
		}
		for attempt, change := range map[string]func(http.Header){
			"other bytes with the signed checksum": nil,
			"other bytes with their own checksum":  func(h http.Header) { h.Set(checksumHeader, base64.StdEncoding.EncodeToString(otherDigest[:])) },
			"other bytes without the checksum":     func(h http.Header) { h.Del(checksumHeader) },
			"an unsigned copy-source header":       func(h http.Header) { h.Set("x-amz-copy-source", "/"+place.Bucket+"/"+otherKey) },
		} {
			status, answer := put(other, change)
			t.Logf("%s, %s: %d %s", kind, attempt, status, answer)
			unchanged(attempt)
			if status/100 == 2 {
				t.Errorf("SECURITY %s: %s was accepted: %d %s", kind, attempt, status, answer)
			}
		}

		allowed := func(origin string) string {
			request, err := http.NewRequestWithContext(ctx, http.MethodOptions, link.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for name := range link.headers {
				if !strings.EqualFold(name, "content-length") {
					names = append(names, strings.ToLower(name))
				}
			}
			request.Header.Set("Origin", origin)
			request.Header.Set("Access-Control-Request-Method", http.MethodPut)
			request.Header.Set("Access-Control-Request-Headers", strings.Join(names, ","))
			if err := store.AllowBrowsers(ctx, []string{"https://console.example.test"}); err != nil {
				t.Fatal(err)
			}
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode/100 != 2 {
				return ""
			}
			return response.Header.Get("Access-Control-Allow-Origin")
		}
		if got := allowed("https://console.example.test"); got != "https://console.example.test" && got != "*" {
			t.Errorf("%s: the console's preflight was allowed %q", kind, got)
		}
		if got := allowed("https://elsewhere.example.test"); got != "" {
			t.Errorf("%s: another origin's preflight was allowed %q", kind, got)
		}
	}

	metadata, err := support.Stat(ctx, supportKey)
	if err != nil || metadata.SHA256 != digest || metadata.Bytes != int64(len(original)) {
		t.Fatalf("support Stat = %+v, %v", metadata, err)
	}
	link, err := support.AuthorizeGet(ctx, supportKey, "report.zip", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	downloaded, err := client.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(downloaded.Body)
	downloaded.Body.Close()
	if err != nil || downloaded.StatusCode != 200 || !bytes.Equal(body, original) || downloaded.Header.Get("Content-Disposition") != `attachment; filename="report.zip"` {
		t.Fatalf("support download: %d %v %v", downloaded.StatusCode, downloaded.Header, err)
	}
	if err := support.Delete(ctx, supportKey); err != nil {
		t.Fatal(err)
	}
	if _, err := support.Stat(ctx, supportKey); !errors.Is(err, diagnosticuploads.ErrNotFound) {
		t.Fatalf("deleted support Stat = %v", err)
	}
}

// The internal address belongs to the server's own storage alone: a workspace's own bucket keeps connecting to public
// addresses only, whatever it names.
func TestOwnBucketNeverUsesTheInternalAddress(t *testing.T) {
	service := New(nil, "test-bucket-custody-key")
	service.WithoutPlans(&ownstorage.Storage{Here: &ownstorage.Place{Endpoint: "https://files.example.test", InternalAddress: "127.0.0.1:1"}, Timeout: time.Second})
	for _, address := range []string{"https://127.0.0.1:1", "https://10.0.0.1:1"} {
		response, err := service.client().Get(address)
		if err == nil {
			response.Body.Close()
		}
		if !errors.Is(err, publicdial.ErrPrivateAddress) {
			t.Fatalf("an own bucket reached %s: %v", address, err)
		}
	}
	if transport, ok := service.client().Transport.(*http.Transport); !ok || transport.Proxy != nil {
		t.Fatalf("an own bucket's client is %T", service.client().Transport)
	}
}
