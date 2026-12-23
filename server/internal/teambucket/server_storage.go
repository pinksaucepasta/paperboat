package teambucket

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	shared "github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// ServerStorage is the server's own S3 (the one support files go to), the default place of every workspace on a server
// without plans. Client must be ownstorage.Client: it may connect to a private address, which a workspace's own bucket
// never may.
type ServerStorage struct {
	Config    config.Diagnostics
	AccessKey string
	SecretKey string
	Client    *http.Client
}

// workspacePrefix is the folder of one workspace. All are equally long, so none contains another, and none is under
// the support files' "diagnostics/".
func workspacePrefix(scope string) string {
	sum := sha256.Sum256([]byte(scope))
	return "workspaces/" + hex.EncodeToString(sum[:])
}

func (o *ServerStorage) store(ctx context.Context, scope string) (*Store, error) {
	return newStore(ctx, shared.Config{UseFiles: true, Endpoint: strings.TrimRight(strings.TrimSpace(o.Config.ObjectEndpoint), "/"),
		Region: o.Config.ObjectRegion, Bucket: o.Config.ObjectBucket, Prefix: workspacePrefix(scope), PathStyle: o.Config.ForcePathStyle,
		AccessKeyID: o.AccessKey}, o.SecretKey, o.Client)
}

// corsRule is the ID of the one CORS rule the server keeps in its bucket.
const corsRule = "paperboat"

// paperboatRule is what pages of origins need for presigned GET and PUT requests.
func paperboatRule(origins []string) types.CORSRule {
	return types.CORSRule{ID: aws.String(corsRule), AllowedOrigins: origins, AllowedMethods: []string{http.MethodGet, http.MethodPut},
		AllowedHeaders: []string{"content-type", "if-none-match", "x-amz-checksum-sha256", "x-amz-meta-paperboat-sha256", "x-amz-sdk-checksum-algorithm"},
		MaxAgeSeconds:  aws.Int32(3600),
	}
}

// AllowBrowsers lets pages of origins (the console's) use presigned GET and PUT requests. Only the rule named
// "paperboat" is written; the bucket may be the operator's own, so every other rule stays, nothing is written when the
// rule is already right, and nothing when the rules cannot be read.
func (o *ServerStorage) AllowBrowsers(ctx context.Context, origins []string) error {
	store, err := o.store(ctx, "")
	if err != nil {
		return err
	}
	want := paperboatRule(origins)
	var rules []types.CORSRule
	present, err := store.client.GetBucketCors(ctx, &s3.GetBucketCorsInput{Bucket: aws.String(o.Config.ObjectBucket)})
	var api smithy.APIError
	switch {
	case err == nil:
		rules = present.CORSRules
	case !errors.As(err, &api) || api.ErrorCode() != "NoSuchCORSConfiguration":
		return fmt.Errorf("read the bucket's CORS rules: %w", err)
	}
	at := slices.IndexFunc(rules, func(r types.CORSRule) bool { return aws.ToString(r.ID) == corsRule })
	switch {
	case at < 0:
		rules = append(rules, want)
	case sameRule(rules[at], want):
		return nil
	default:
		rules[at] = want
	}
	if _, err = store.client.PutBucketCors(ctx, &s3.PutBucketCorsInput{Bucket: aws.String(o.Config.ObjectBucket), CORSConfiguration: &types.CORSConfiguration{CORSRules: rules}}); err != nil {
		return fmt.Errorf("write the bucket's CORS rules: %w", err)
	}
	return nil
}

// sameRule compares what a rule allows; a storage service may answer headers in another case or order.
func sameRule(a, b types.CORSRule) bool {
	set := func(values []string) string {
		out := slices.Clone(values)
		for i := range out {
			out[i] = strings.ToLower(out[i])
		}
		slices.Sort(out)
		return strings.Join(out, "\n")
	}
	return set(a.AllowedOrigins) == set(b.AllowedOrigins) && set(a.AllowedMethods) == set(b.AllowedMethods) &&
		set(a.AllowedHeaders) == set(b.AllowedHeaders) && aws.ToInt32(a.MaxAgeSeconds) == aws.ToInt32(b.MaxAgeSeconds)
}
