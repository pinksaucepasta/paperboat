module github.com/pinksaucepasta/paperboat/server

go 1.27.5

require (
	github.com/aws/aws-sdk-go-v2 v1.48.0
	github.com/aws/aws-sdk-go-v2/config v1.33.18
	github.com/aws/aws-sdk-go-v2/credentials v1.21.0
	github.com/aws/aws-sdk-go-v2/service/s3 v1.97.3
	github.com/aws/smithy-go v1.28.9
	github.com/coder/websocket v1.8.15
	github.com/coreos/go-oidc/v3 v3.22.0
	github.com/descope/virtualwebauthn v1.0.5
	github.com/elimity-com/scim v0.0.0-20261209071753-8fd06e39fd23
	github.com/felixge/httpsnoop v1.1.0
	github.com/fxamacker/cbor/v2 v2.9.4
	github.com/getsentry/sentry-go v0.49.0
	github.com/go-jose/go-jose/v4 v4.1.8
	github.com/go-webauthn/webauthn v0.18.2
	github.com/golang-jwt/jwt/v5 v5.3.1
	github.com/google/go-github/v88 v88.0.0
	github.com/google/uuid v1.6.0
	github.com/jackc/pgx/v5 v5.9.2
	github.com/jackc/puddle/v2 v2.2.2
	github.com/miekg/dns v1.1.73
	github.com/modelcontextprotocol/go-sdk v1.9.1
	github.com/ory/dockertest/v3 v3.12.0
	github.com/pinksaucepasta/paperboat/shared v0.0.0
	github.com/pressly/goose/v3 v3.26.0
	github.com/realclientip/realclientip-go v1.0.0
	github.com/scim2/filter-parser/v2 v2.3.1
	github.com/xeipuuv/gojsonschema v1.2.0
	golang.org/x/crypto v0.61.0
	golang.org/x/net v0.65.0
	golang.org/x/oauth2 v0.37.0
	golang.org/x/sync v0.25.0
)

require (
	cloud.google.com/go/auth v0.18.2 // indirect
	cloud.google.com/go/auth/oauth2adapt v0.2.8 // indirect
	cloud.google.com/go/compute/metadata v0.9.0 // indirect
	dario.cat/mergo v1.0.0 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/azcore v1.24.0 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/azidentity v1.15.0 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/internal v1.13.0 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/dns/armdns v1.2.0 // indirect
	github.com/Azure/go-ansiterm v0.0.0-20230124172434-306776ec8161 // indirect
	github.com/AzureAD/microsoft-authentication-library-for-go v1.10.1 // indirect
	github.com/G-Core/gcore-dns-sdk-go v0.3.0 // indirect
	github.com/Microsoft/go-winio v0.6.2 // indirect
	github.com/Nvveen/Gotty v0.0.0-20120604004816-cd527374f1e5 // indirect
	github.com/PuerkitoBio/goquery v1.10.2 // indirect
	github.com/PuerkitoBio/purell v1.1.1 // indirect
	github.com/PuerkitoBio/urlesc v0.0.0-20170810143723-de5bf2ad4578 // indirect
	github.com/andybalholm/cascadia v1.3.3 // indirect
	github.com/asaskevich/govalidator v0.0.0-20230301143203-a9d515a09cc2 // indirect
	github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream v1.7.8 // indirect
	github.com/aws/aws-sdk-go-v2/feature/ec2/imds v1.20.9 // indirect
	github.com/aws/aws-sdk-go-v2/internal/configsources v1.5.12 // indirect
	github.com/aws/aws-sdk-go-v2/internal/endpoints/v2 v2.8.12 // indirect
	github.com/aws/aws-sdk-go-v2/internal/v4a v1.5.12 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding v1.13.25 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/checksum v1.9.13 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/presigned-url v1.14.12 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/s3shared v1.19.21 // indirect
	github.com/aws/aws-sdk-go-v2/service/route53 v1.70.10 // indirect
	github.com/aws/aws-sdk-go-v2/service/signin v1.13.1 // indirect
	github.com/aws/aws-sdk-go-v2/service/sso v1.39.5 // indirect
	github.com/aws/aws-sdk-go-v2/service/ssooidc v1.44.5 // indirect
	github.com/aws/aws-sdk-go-v2/service/sts v1.52.0 // indirect
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/boombuler/barcode v1.0.2 // indirect
	github.com/cenkalti/backoff/v4 v4.3.0 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/clbanning/mxj v1.8.4 // indirect
	github.com/containerd/continuity v0.4.5 // indirect
	github.com/digitalocean/godo v1.148.0 // indirect
	github.com/dnsimple/dnsimple-go/v8 v8.0.0 // indirect
	github.com/docker/cli v27.5.1+incompatible // indirect
	github.com/docker/docker v27.5.1+incompatible // indirect
	github.com/docker/go-connections v0.7.0 // indirect
	github.com/docker/go-units v0.5.0 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-openapi/analysis v0.19.16 // indirect
	github.com/go-openapi/errors v0.19.9 // indirect
	github.com/go-openapi/jsonpointer v1.0.0 // indirect
	github.com/go-openapi/jsonreference v1.0.0 // indirect
	github.com/go-openapi/loads v0.20.0 // indirect
	github.com/go-openapi/runtime v0.19.24 // indirect
	github.com/go-openapi/spec v0.20.0 // indirect
	github.com/go-openapi/strfmt v0.19.11 // indirect
	github.com/go-openapi/swag v0.27.1 // indirect
	github.com/go-openapi/swag/cmdutils v0.27.1 // indirect
	github.com/go-openapi/swag/conv v0.27.1 // indirect
	github.com/go-openapi/swag/fileutils v0.27.1 // indirect
	github.com/go-openapi/swag/jsonutils v0.27.1 // indirect
	github.com/go-openapi/swag/loading v0.27.1 // indirect
	github.com/go-openapi/swag/mangling v0.27.1 // indirect
	github.com/go-openapi/swag/netutils v0.27.1 // indirect
	github.com/go-openapi/swag/pools v0.27.1 // indirect
	github.com/go-openapi/swag/stringutils v0.27.1 // indirect
	github.com/go-openapi/swag/typeutils v0.27.1 // indirect
	github.com/go-openapi/swag/yamlutils v0.27.1 // indirect
	github.com/go-openapi/validate v0.20.0 // indirect
	github.com/go-resty/resty/v2 v2.17.2 // indirect
	github.com/go-stack/stack v1.8.0 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/go-webauthn/x v0.3.1 // indirect
	github.com/gofrs/flock v0.10.0 // indirect
	github.com/gogo/protobuf v1.3.2 // indirect
	github.com/google/go-querystring v1.2.0 // indirect
	github.com/google/go-tpm v0.9.8 // indirect
	github.com/google/jsonschema-go v0.4.3 // indirect
	github.com/google/s2a-go v0.1.9 // indirect
	github.com/google/shlex v0.0.0-20191202100458-e7afc7fbc510 // indirect
	github.com/googleapis/enterprise-certificate-proxy v0.3.11 // indirect
	github.com/googleapis/gax-go/v2 v2.17.0 // indirect
	github.com/hashicorp/go-cleanhttp v0.5.2 // indirect
	github.com/hashicorp/go-retryablehttp v0.7.7 // indirect
	github.com/hetznercloud/hcloud-go/v2 v2.27.0 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/john-k/dnsmadeeasy v1.1.0 // indirect
	github.com/josharian/intern v1.0.0 // indirect
	github.com/kolo/xmlrpc v0.0.0-20201022064351-38db28db192b // indirect
	github.com/kylelemons/godebug v1.1.0 // indirect
	github.com/libdns/alidns v1.0.7 // indirect
	github.com/libdns/all-inkl v0.2.6 // indirect
	github.com/libdns/arvancloud v0.1.0 // indirect
	github.com/libdns/autodns v0.1.0 // indirect
	github.com/libdns/azure v0.6.0 // indirect
	github.com/libdns/binarylane v0.1.0 // indirect
	github.com/libdns/bluecat v0.1.8 // indirect
	github.com/libdns/bunny v1.6.1 // indirect
	github.com/libdns/cloudflare v0.2.2 // indirect
	github.com/libdns/cloudns v1.2.0 // indirect
	github.com/libdns/connbyte v0.1.1 // indirect
	github.com/libdns/conoha v0.1.1 // indirect
	github.com/libdns/desec v1.1.1 // indirect
	github.com/libdns/digitalocean v0.0.0-20250606071607-dfa7af5c2e31 // indirect
	github.com/libdns/dinahosting/v2 v2.0.1 // indirect
	github.com/libdns/directadmin v0.4.2 // indirect
	github.com/libdns/dnsexit v1.2.0 // indirect
	github.com/libdns/dnsimple v0.5.0 // indirect
	github.com/libdns/dnsmadeeasy v1.2.1 // indirect
	github.com/libdns/dnsupdate v0.0.0-20260121201600-04be14686a54 // indirect
	github.com/libdns/domainchief v0.2.0 // indirect
	github.com/libdns/domainnameshop v0.2.2 // indirect
	github.com/libdns/dynu v1.0.0 // indirect
	github.com/libdns/dynv6 v1.1.1 // indirect
	github.com/libdns/easydns v1.1.1 // indirect
	github.com/libdns/edgeone v1.0.3 // indirect
	github.com/libdns/enum v1.1.0 // indirect
	github.com/libdns/gandi v1.2.1 // indirect
	github.com/libdns/gcore v0.0.0-20250427050847-9964da923833 // indirect
	github.com/libdns/glesys v1.0.0 // indirect
	github.com/libdns/godaddy v1.1.0 // indirect
	github.com/libdns/googleclouddns v1.2.0 // indirect
	github.com/libdns/hetzner/v2 v2.0.1 // indirect
	github.com/libdns/hosterby v1.0.1 // indirect
	github.com/libdns/httpnet v1.0.0 // indirect
	github.com/libdns/huaweicloud v1.0.1 // indirect
	github.com/libdns/infomaniak v0.3.0 // indirect
	github.com/libdns/inwx v0.3.1 // indirect
	github.com/libdns/ionos v1.3.0 // indirect
	github.com/libdns/libdns v1.1.1 // indirect
	github.com/libdns/linode v0.5.0 // indirect
	github.com/libdns/loopia v1.0.1 // indirect
	github.com/libdns/luadns v0.2.0 // indirect
	github.com/libdns/mailinabox v1.0.0 // indirect
	github.com/libdns/metaname v0.4.1 // indirect
	github.com/libdns/mijnhost v1.4.0 // indirect
	github.com/libdns/mittwald v1.0.1 // indirect
	github.com/libdns/muumuu v0.1.1 // indirect
	github.com/libdns/mythicbeasts v1.0.6 // indirect
	github.com/libdns/namecheap v1.0.0 // indirect
	github.com/libdns/namedotcom v0.9.0 // indirect
	github.com/libdns/nameocean v0.1.1 // indirect
	github.com/libdns/namesilo v1.1.1 // indirect
	github.com/libdns/neoserv v0.4.0 // indirect
	github.com/libdns/netcup v1.0.0 // indirect
	github.com/libdns/netlify v1.2.0 // indirect
	github.com/libdns/netnod v1.0.0 // indirect
	github.com/libdns/nfsn v1.0.0 // indirect
	github.com/libdns/njalla v1.0.0 // indirect
	github.com/libdns/noderings v0.1.0 // indirect
	github.com/libdns/oraclecloud v1.1.2 // indirect
	github.com/libdns/ovh v1.1.1 // indirect
	github.com/libdns/parspack v0.1.0 // indirect
	github.com/libdns/porkbun v1.1.0 // indirect
	github.com/libdns/powerdns v0.1.4 // indirect
	github.com/libdns/regfish v0.2.0 // indirect
	github.com/libdns/rfc2136 v1.0.1 // indirect
	github.com/libdns/route53 v1.6.3 // indirect
	github.com/libdns/scaleway v0.3.1 // indirect
	github.com/libdns/selectel v1.2.0 // indirect
	github.com/libdns/servercow v0.4.0 // indirect
	github.com/libdns/simplydotcom v1.1.0 // indirect
	github.com/libdns/spaceship v1.0.0 // indirect
	github.com/libdns/tecnocratica v0.1.5 // indirect
	github.com/libdns/tencentcloud v1.4.3 // indirect
	github.com/libdns/thelittlehost v1.0.1 // indirect
	github.com/libdns/timeweb v1.1.1 // indirect
	github.com/libdns/transip v1.3.1 // indirect
	github.com/libdns/vercel v0.1.0 // indirect
	github.com/libdns/vultr/v2 v2.0.4 // indirect
	github.com/libdns/wedos v1.0.4 // indirect
	github.com/libdns/westcn v1.0.2 // indirect
	github.com/linode/linodego v1.56.0 // indirect
	github.com/luadns/luadns-go v0.3.0 // indirect
	github.com/luv2code/gomiabdns v1.1.0 // indirect
	github.com/mailru/easyjson v0.7.6 // indirect
	github.com/mfridman/interpolate v0.0.2 // indirect
	github.com/mholt/acmez/v3 v3.1.7 // indirect
	github.com/mitchellh/mapstructure v1.4.0 // indirect
	github.com/mittwald/api-client-go v0.2.240 // indirect
	github.com/mittwald/go-powerdns v0.6.6 // indirect
	github.com/moby/docker-image-spec v1.3.1 // indirect
	github.com/moby/sys/user v0.3.0 // indirect
	github.com/moby/term v0.5.0 // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/netlify/open-api/v2 v2.40.0 // indirect
	github.com/opencontainers/go-digest v1.0.0 // indirect
	github.com/opencontainers/image-spec v1.1.1 // indirect
	github.com/opencontainers/runc v1.2.9 // indirect
	github.com/oracle/oci-go-sdk/v65 v65.109.2 // indirect
	github.com/ovh/go-ovh v1.10.0 // indirect
	github.com/pbergman/http-client-utils v0.3.0 // indirect
	github.com/pbergman/libdns-provider v0.2.1 // indirect
	github.com/philhofer/fwd v1.2.0 // indirect
	github.com/pkg/browser v0.0.0-20240102092130-5ac0b6a4141c // indirect
	github.com/pkg/errors v0.9.1 // indirect
	github.com/pquerna/otp v1.5.0 // indirect
	github.com/prometheus/client_golang v1.24.1 // indirect
	github.com/prometheus/client_model v0.6.3 // indirect
	github.com/prometheus/common v0.71.0 // indirect
	github.com/prometheus/procfs v0.21.1 // indirect
	github.com/q-uint/parser v0.3.1 // indirect
	github.com/q-uint/xsd-datetime v1.0.0 // indirect
	github.com/regfish/regfish-dnsapi-go v0.4.0 // indirect
	github.com/scaleway/scaleway-sdk-go v1.0.0-beta.36 // indirect
	github.com/segmentio/asm v1.2.0 // indirect
	github.com/segmentio/encoding v0.5.4 // indirect
	github.com/sethvargo/go-retry v0.3.0 // indirect
	github.com/shopspring/decimal v1.4.0 // indirect
	github.com/sirupsen/logrus v1.9.3 // indirect
	github.com/sony/gobreaker v0.5.0 // indirect
	github.com/tailscale/hujson v0.0.0-20261208193648-91791f591629 // indirect
	github.com/tiaguinho/gosoap v1.4.4 // indirect
	github.com/tidwall/gjson v1.18.0 // indirect
	github.com/tidwall/match v1.1.1 // indirect
	github.com/tidwall/pretty v1.2.0 // indirect
	github.com/tinylib/msgp v1.6.4 // indirect
	github.com/vultr/govultr/v3 v3.20.0 // indirect
	github.com/x448/float16 v0.8.4 // indirect
	github.com/xeipuuv/gojsonpointer v0.0.0-20190905194746-02993c407bfb // indirect
	github.com/xeipuuv/gojsonreference v0.0.0-20180127040603-bd5ef7bd5415 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	github.com/youmark/pkcs8 v0.0.0-20240726163527-a2c0da244d78 // indirect
	go.mongodb.org/mongo-driver v1.4.4 // indirect
	go.opentelemetry.io/auto/sdk v1.2.1 // indirect
	go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp v0.70.0 // indirect
	go.opentelemetry.io/otel v1.47.0 // indirect
	go.opentelemetry.io/otel/log v1.47.0 // indirect
	go.opentelemetry.io/otel/metric v1.47.0 // indirect
	go.opentelemetry.io/otel/trace v1.47.0 // indirect
	go.uber.org/multierr v1.11.0 // indirect
	go.uber.org/zap v1.28.0 // indirect
	go.yaml.in/yaml/v2 v2.4.4 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/mod v0.43.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	golang.org/x/tools v0.53.0 // indirect
	google.golang.org/api v0.264.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260819154853-08b0e4226688 // indirect
	google.golang.org/grpc v1.83.1 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	gopkg.in/ini.v1 v1.67.0 // indirect
	gopkg.in/yaml.v2 v2.4.0 // indirect
)

replace github.com/pinksaucepasta/paperboat/shared => ../shared

replace tailscale.com => github.com/paperboat-oss/tailscale v1.103.0-pre.0.20270101204740-e87c482c0cff
