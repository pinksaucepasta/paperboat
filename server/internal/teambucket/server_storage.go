package teambucket

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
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

// AllowBrowsers sets the bucket's CORS rule: pages of origins (the console's) may use presigned GET and PUT requests.
func (o *ServerStorage) AllowBrowsers(ctx context.Context, origins []string) error {
	store, err := o.store(ctx, "")
	if err != nil {
		return err
	}
	_, err = store.client.PutBucketCors(ctx, &s3.PutBucketCorsInput{Bucket: aws.String(o.Config.ObjectBucket), CORSConfiguration: &types.CORSConfiguration{CORSRules: []types.CORSRule{{
		AllowedOrigins: origins, AllowedMethods: []string{http.MethodGet, http.MethodPut},
		AllowedHeaders: []string{"content-type", "if-none-match", "x-amz-checksum-sha256", "x-amz-meta-paperboat-sha256", "x-amz-sdk-checksum-algorithm"},
		MaxAgeSeconds:  aws.Int32(3600),
	}}}})
	return err
}
