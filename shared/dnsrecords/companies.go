package dnsrecords

import (
	"github.com/libdns/alidns"
	allinkl "github.com/libdns/all-inkl"
	"github.com/libdns/arvancloud"
	"github.com/libdns/autodns"
	"github.com/libdns/azure"
	"github.com/libdns/binarylane"
	"github.com/libdns/bluecat"
	"github.com/libdns/bunny"
	"github.com/libdns/cloudflare"
	"github.com/libdns/cloudns"
	"github.com/libdns/connbyte"
	conohav3 "github.com/libdns/conoha"
	"github.com/libdns/desec"
	"github.com/libdns/digitalocean"
	dinahosting "github.com/libdns/dinahosting/v2"
	"github.com/libdns/directadmin"
	"github.com/libdns/dnsexit"
	"github.com/libdns/dnsimple"
	"github.com/libdns/dnsmadeeasy"
	"github.com/libdns/dnsupdate"
	"github.com/libdns/domainchief"
	"github.com/libdns/domainnameshop"
	"github.com/libdns/dynu"
	"github.com/libdns/dynv6"
	"github.com/libdns/easydns"
	"github.com/libdns/edgeone"
	"github.com/libdns/enum"
	"github.com/libdns/gandi"
	"github.com/libdns/gcore"
	"github.com/libdns/glesys"
	"github.com/libdns/godaddy"
	"github.com/libdns/googleclouddns"
	"github.com/libdns/he"
	hetzner "github.com/libdns/hetzner/v2"
	"github.com/libdns/hosterby"
	"github.com/libdns/httpnet"
	"github.com/libdns/huaweicloud"
	"github.com/libdns/infomaniak"
	"github.com/libdns/inwx"
	"github.com/libdns/ionos"
	"github.com/libdns/linode"
	"github.com/libdns/loopia"
	"github.com/libdns/luadns"
	"github.com/libdns/mailinabox"
	"github.com/libdns/metaname"
	"github.com/libdns/mijnhost"
	"github.com/libdns/mittwald"
	"github.com/libdns/muumuu"
	"github.com/libdns/mythicbeasts"
	"github.com/libdns/namecheap"
	"github.com/libdns/namedotcom"
	"github.com/libdns/nameocean"
	"github.com/libdns/namesilo"
	"github.com/libdns/neoserv"
	"github.com/libdns/netcup"
	"github.com/libdns/netlify"
	"github.com/libdns/netnod"
	"github.com/libdns/nfsn"
	"github.com/libdns/njalla"
	"github.com/libdns/noderings"
	"github.com/libdns/oraclecloud"
	"github.com/libdns/ovh"
	"github.com/libdns/parspack"
	"github.com/libdns/porkbun"
	"github.com/libdns/powerdns"
	"github.com/libdns/pph"
	libdnsregery "github.com/libdns/regery"
	"github.com/libdns/regfish"
	"github.com/libdns/rfc2136"
	"github.com/libdns/route53"
	"github.com/libdns/scaleway"
	"github.com/libdns/selectel"
	"github.com/libdns/servercow"
	"github.com/libdns/simplydotcom"
	libdnsspaceship "github.com/libdns/spaceship"
	"github.com/libdns/tecnocratica"
	"github.com/libdns/tencentcloud"
	"github.com/libdns/thelittlehost"
	"github.com/libdns/timeweb"
	"github.com/libdns/transip"
	"github.com/libdns/vercel"
	"github.com/libdns/volcengine"
	vultr "github.com/libdns/vultr/v2"
	"github.com/libdns/websupport/websupport"
	"github.com/libdns/wedos"
	"github.com/libdns/westcn"
)

// companies are the libdns modules that can add, read and delete address and TXT records. Not here: acmedns (no address
// records), dode, ednsde and nanelo (cannot read), unifi (does not check whom it sends the key to), cert-manager (no company)
// and modules on the interface before libdns 1.0. minTTL comes from the module or from lego.
var companies = []Company{
	{Name: "alidns", Label: "Alibaba Cloud DNS", minTTL: 600, nameServers: []string{"alidns.com", "hichina.com"}, Fields: []Field{
		{Name: "access_key_id", Label: "Access key ID", Required: true},
		{Name: "access_key_secret", Label: "Access key secret", Secret: true, Required: true},
		{Name: "region_id", Label: "Region"},
		{Name: "security_token", Label: "Security token", Secret: true},
	}, open: func(v map[string]string) provider {
		return &alidns.Provider{CredentialInfo: alidns.CredentialInfo{AccessKeyID: v["access_key_id"], AccessKeySecret: v["access_key_secret"], RegionID: v["region_id"], SecurityToken: v["security_token"]}}
	}},
	{Name: "all-inkl", Label: "ALL-INKL", minTTL: 600, nameServers: []string{"kasserver.com"}, Fields: []Field{
		{Name: "kas_username", Label: "KAS user name", Required: true},
		{Name: "kas_password", Label: "KAS password", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &allinkl.Provider{KasUsername: v["kas_username"], KasPassword: v["kas_password"]}
	}},
	{Name: "arvancloud", Label: "ArvanCloud", minTTL: 600, nameServers: []string{"arvancdn.ir", "arvancdn.com"}, Fields: []Field{
		{Name: "auth_api_key", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &arvancloud.Provider{AuthAPIKey: v["auth_api_key"]}
	}},
	{Name: "autodns", Label: "AutoDNS (InterNetX)", minTTL: 600, nameServers: []string{"ns14.net"}, Fields: []Field{
		{Name: "username", Label: "User name", Required: true},
		{Name: "password", Label: "Password", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return autodns.NewWithDefaults(v["username"], v["password"])
	}},
	{Name: "azure", Label: "Azure DNS", nameServers: []string{"azure-dns.com", "azure-dns.net", "azure-dns.org", "azure-dns.info"}, Fields: []Field{
		{Name: "subscription_id", Label: "Subscription ID", Required: true},
		{Name: "resource_group_name", Label: "Resource group", Required: true},
		{Name: "tenant_id", Label: "Directory (tenant) ID", Required: true},
		{Name: "client_id", Label: "Application (client) ID", Required: true},
		{Name: "client_secret", Label: "Client secret", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &azure.Provider{SubscriptionId: v["subscription_id"], ResourceGroupName: v["resource_group_name"], TenantId: v["tenant_id"], ClientId: v["client_id"], ClientSecret: v["client_secret"]}
	}},
	{Name: "binarylane", Label: "BinaryLane", minTTL: 3600, nameServers: []string{"binarylane.com.au"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &binarylane.Provider{APIToken: v["api_token"]}
	}},
	{Name: "bluecat", Label: "BlueCat Address Manager", Fields: []Field{
		{Name: "server_url", Label: "Server address", Required: true},
		{Name: "username", Label: "User name", Required: true},
		{Name: "password", Label: "Password", Secret: true, Required: true},
		{Name: "configuration_name", Label: "Configuration", Required: true},
		{Name: "view_name", Label: "View", Required: true},
	}, open: func(v map[string]string) provider {
		return &bluecat.Provider{ServerURL: v["server_url"], Username: v["username"], Password: v["password"], ConfigurationName: v["configuration_name"], ViewName: v["view_name"]}
	}},
	{Name: "bunny", Label: "bunny.net", nameServers: []string{"bunny.net"}, Fields: []Field{
		{Name: "access_key", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &bunny.Provider{AccessKey: v["access_key"]}
	}},
	{Name: "cloudflare", Label: "Cloudflare", exactDelete: true, nameServers: []string{"cloudflare.com"}, Fields: []Field{
		{Name: "api_token", Label: "API token (Zone / DNS / Edit and Zone / Zone / Read)", Secret: true, Required: true},
		{Name: "zone_token", Label: "Second token that may read the zones, when the first may not", Secret: true},
	}, open: func(v map[string]string) provider {
		return &cloudflare.Provider{APIToken: v["api_token"], ZoneToken: v["zone_token"]}
	}},
	{Name: "cloudns", Label: "ClouDNS", nameServers: []string{"cloudns.net", "cloudns.uk"}, Fields: []Field{
		{Name: "auth_id", Label: "API user ID"},
		{Name: "sub_auth_id", Label: "API sub-user ID"},
		{Name: "auth_password", Label: "API password", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &cloudns.Provider{AuthId: v["auth_id"], SubAuthId: v["sub_auth_id"], AuthPassword: v["auth_password"]}
	}},
	{Name: "connbyte", Label: "ConnByte", Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &connbyte.Provider{APIToken: v["api_token"]}
	}},
	{Name: "conoha", Label: "ConoHa", nameServers: []string{"conoha.io"}, Fields: []Field{
		{Name: "api_tenant_id", Label: "Tenant ID", Required: true},
		{Name: "api_user_id", Label: "API user ID", Required: true},
		{Name: "api_password", Label: "API password", Secret: true, Required: true},
		{Name: "region", Label: "Region"},
	}, open: func(v map[string]string) provider {
		return &conohav3.Provider{APITenantID: v["api_tenant_id"], APIUserID: v["api_user_id"], APIPassword: v["api_password"], Region: v["region"]}
	}},
	{Name: "desec", Label: "deSEC", minTTL: 3600, nameServers: []string{"desec.io", "desec.org"}, Fields: []Field{
		{Name: "token", Label: "Token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &desec.Provider{Token: v["token"]}
	}},
	{Name: "digitalocean", Label: "DigitalOcean", nameServers: []string{"digitalocean.com"}, Fields: []Field{
		{Name: "auth_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &digitalocean.Provider{APIToken: v["auth_token"]}
	}},
	{Name: "dinahosting", Label: "Dinahosting", minTTL: 300, nameServers: []string{"dinahosting.com"}, Fields: []Field{
		{Name: "username", Label: "User name", Required: true},
		{Name: "password", Label: "Password", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &dinahosting.Provider{Username: v["username"], Password: v["password"]}
	}},
	{Name: "directadmin", Label: "DirectAdmin", minTTL: 300, Fields: []Field{
		{Name: "host", Label: "Server address", Required: true},
		{Name: "user", Label: "User name", Required: true},
		{Name: "login_key", Label: "Login key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &directadmin.Provider{ServerURL: v["host"], User: v["user"], LoginKey: v["login_key"]}
	}},
	{Name: "dnsexit", Label: "DNSExit", minTTL: 300, nameServers: []string{"dnsexit.com"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &dnsexit.Provider{APIKey: v["api_key"]}
	}},
	{Name: "dnsimple", Label: "DNSimple", nameServers: []string{"dnsimple.com", "dnsimple-edge.com", "dnsimple-edge.net", "dnsimple-edge.org"}, Fields: []Field{
		{Name: "api_access_token", Label: "API access token", Secret: true, Required: true},
		{Name: "account_id", Label: "Account ID"},
	}, open: func(v map[string]string) provider {
		return &dnsimple.Provider{APIAccessToken: v["api_access_token"], AccountID: v["account_id"]}
	}},
	{Name: "dnsmadeeasy", Label: "DNS Made Easy", minTTL: 120, nameServers: []string{"dnsmadeeasy.com"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "secret_key", Label: "Secret key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &dnsmadeeasy.Provider{APIKey: v["api_key"], SecretKey: v["secret_key"]}
	}},
	{Name: "dnsupdate", Label: "DNS UPDATE with one TSIG line", Fields: []Field{
		{Name: "addr", Label: "Name server and port", Required: true},
		{Name: "tsig", Label: "TSIG key as algorithm:name:secret", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &dnsupdate.Provider{Addr: v["addr"], TSIG: v["tsig"]}
	}},
	{Name: "domainchief", Label: "Domain Chief", minTTL: 300, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &domainchief.Provider{APIToken: v["api_token"]}
	}},
	{Name: "domainnameshop", Label: "Domeneshop", minTTL: 120, nameServers: []string{"hyp.net"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
		{Name: "api_secret", Label: "API secret", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &domainnameshop.Provider{APIToken: v["api_token"], APISecret: v["api_secret"]}
	}},
	{Name: "dynu", Label: "Dynu", minTTL: 300, nameServers: []string{"dynu.com"}, Fields: []Field{
		{Name: "api_token", Label: "API key", Secret: true, Required: true},
		{Name: "own_domain", Label: "Domain, when it is one of Dynu's own"},
	}, open: func(v map[string]string) provider {
		return &dynu.Provider{APIToken: v["api_token"], OwnDomain: v["own_domain"]}
	}},
	{Name: "dynv6", Label: "dynv6", nameServers: []string{"dynv6.com"}, Fields: []Field{
		{Name: "token", Label: "HTTP token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &dynv6.Provider{Token: v["token"]}
	}},
	{Name: "easydns", Label: "easyDNS", minTTL: 300, nameServers: []string{"easydns.com", "easydns.net", "easydns.org"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &easydns.Provider{APIToken: v["api_token"], APIKey: v["api_key"]}
	}},
	{Name: "edgeone", Label: "Tencent EdgeOne", minTTL: 300, Fields: []Field{
		{Name: "secret_id", Label: "Secret ID", Required: true},
		{Name: "secret_key", Label: "Secret key", Secret: true, Required: true},
		{Name: "session_token", Label: "Session token", Secret: true},
		{Name: "region", Label: "Region"},
	}, open: func(v map[string]string) provider {
		return &edgeone.Provider{SecretId: v["secret_id"], SecretKey: v["secret_key"], SessionToken: v["session_token"], Region: v["region"]}
	}},
	{Name: "enum", Label: "enum", minTTL: 300, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "project_id", Label: "Project ID"},
	}, open: func(v map[string]string) provider {
		return &enum.Provider{APIKey: v["api_key"], ProjectID: v["project_id"]}
	}},
	{Name: "gandi", Label: "Gandi", minTTL: 300, nameServers: []string{"gandi.net"}, Fields: []Field{
		{Name: "bearer_token", Label: "Personal access token", Secret: true, Required: true},
		{Name: "sharing_id", Label: "Organisation (sharing) ID"},
	}, open: func(v map[string]string) provider {
		return &gandi.Provider{BearerToken: v["bearer_token"], SharingId: v["sharing_id"]}
	}},
	{Name: "gcore", Label: "Gcore", minTTL: 120, nameServers: []string{"gcorelabs.net", "gcdn.services"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &gcore.Provider{APIKey: v["api_key"]}
	}},
	{Name: "glesys", Label: "GleSYS", minTTL: 300, nameServers: []string{"namesystem.se"}, Fields: []Field{
		{Name: "project", Label: "Project", Required: true},
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &glesys.Provider{Project: v["project"], APIKey: v["api_key"]}
	}},
	{Name: "godaddy", Label: "GoDaddy", minTTL: 600, nameServers: []string{"domaincontrol.com"}, Fields: []Field{
		{Name: "api_token", Label: "API key and secret as key:secret", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &godaddy.Provider{APIToken: v["api_token"]}
	}},
	{Name: "googleclouddns", Label: "Google Cloud DNS", nameServers: []string{"googledomains.com"}, Fields: []Field{
		{Name: "gcp_project", Label: "Project ID", Required: true},
		{Name: "gcp_application_default", Label: "File with the service account's JSON key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &googleclouddns.Provider{Project: v["gcp_project"], ServiceAccountJSON: v["gcp_application_default"]}
	}},
	{Name: "hetzner", Label: "Hetzner", nameServers: []string{"hetzner.com", "hetzner.de"}, Fields: []Field{
		{Name: "api_token", Label: "API token of the project in Hetzner Console", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &hetzner.Provider{APIToken: v["api_token"]}
	}},
	{Name: "he", Label: "Hurricane Electric", minTTL: 300, nameServers: []string{"he.net"}, Fields: []Field{
		{Name: "api_key", Label: "Dynamic DNS key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &he.Provider{APIKey: v["api_key"]}
	}},
	{Name: "hosterby", Label: "hoster.by", minTTL: 600, nameServers: []string{"hoster.by"}, Fields: []Field{
		{Name: "access_key", Label: "Access key", Required: true},
		{Name: "secret_key", Label: "Secret key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &hosterby.Provider{AccessKey: v["access_key"], SecretKey: v["secret_key"]}
	}},
	{Name: "httpnet", Label: "http.net", Fields: []Field{
		{Name: "auth_token", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &httpnet.Provider{AuthToken: v["auth_token"]}
	}},
	{Name: "huaweicloud", Label: "Huawei Cloud DNS", minTTL: 300, nameServers: []string{"huaweicloud-dns.com", "huaweicloud-dns.cn", "huaweicloud-dns.net", "huaweicloud-dns.org"}, Fields: []Field{
		{Name: "access_key_id", Label: "Access key ID", Required: true},
		{Name: "secret_access_key", Label: "Secret access key", Secret: true, Required: true},
		{Name: "region_id", Label: "Region"},
	}, open: func(v map[string]string) provider {
		return &huaweicloud.Provider{AccessKeyId: v["access_key_id"], SecretAccessKey: v["secret_access_key"], RegionId: v["region_id"]}
	}},
	{Name: "infomaniak", Label: "Infomaniak", minTTL: 300, nameServers: []string{"infomaniak.ch", "infomaniak.com"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &infomaniak.Provider{APIToken: v["api_token"]}
	}},
	{Name: "inwx", Label: "INWX", minTTL: 300, nameServers: []string{"inwx.de", "inwx.eu", "inwx.com"}, Fields: []Field{
		{Name: "username", Label: "User name", Required: true},
		{Name: "password", Label: "Password", Secret: true, Required: true},
		{Name: "shared_secret", Label: "Two-factor secret", Secret: true},
	}, open: func(v map[string]string) provider {
		return &inwx.Provider{Username: v["username"], Password: v["password"], SharedSecret: v["shared_secret"]}
	}},
	{Name: "ionos", Label: "IONOS", minTTL: 300, nameServers: []string{"ui-dns.com", "ui-dns.de", "ui-dns.org", "ui-dns.biz"}, Fields: []Field{
		{Name: "auth_api_token", Label: "API key as prefix.secret", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &ionos.Provider{AuthAPIToken: v["auth_api_token"]}
	}},
	{Name: "linode", Label: "Linode (Akamai)", minTTL: 300, nameServers: []string{"linode.com"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &linode.Provider{APIToken: v["api_token"]}
	}},
	{Name: "loopia", Label: "Loopia", minTTL: 300, nameServers: []string{"loopia.se"}, Fields: []Field{
		{Name: "username", Label: "API user name", Required: true},
		{Name: "password", Label: "API password", Secret: true, Required: true},
		{Name: "customer", Label: "Customer number"},
	}, open: func(v map[string]string) provider {
		return &loopia.Provider{Username: v["username"], Password: v["password"], Customer: v["customer"]}
	}},
	{Name: "luadns", Label: "LuaDNS", minTTL: 300, nameServers: []string{"luadns.net"}, Fields: []Field{
		{Name: "email", Label: "E-mail address", Required: true},
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &luadns.Provider{Email: v["email"], APIKey: v["api_key"]}
	}},
	{Name: "mailinabox", Label: "Mail-in-a-Box", minTTL: 300, Fields: []Field{
		{Name: "api_url", Label: "API address", Required: true},
		{Name: "email_address", Label: "E-mail address", Required: true},
		{Name: "password", Label: "Password", Secret: true, Required: true},
		{Name: "totp_secret", Label: "Two-factor secret", Secret: true},
	}, open: func(v map[string]string) provider {
		return &mailinabox.Provider{APIURL: v["api_url"], EmailAddress: v["email_address"], Password: v["password"], TOTPSecret: v["totp_secret"]}
	}},
	{Name: "metaname", Label: "Metaname", minTTL: 300, nameServers: []string{"metaname.net"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "account_reference", Label: "Account reference", Required: true},
	}, open: func(v map[string]string) provider {
		return &metaname.Provider{APIKey: v["api_key"], AccountReference: v["account_reference"]}
	}},
	{Name: "mijnhost", Label: "mijn.host", minTTL: 300, nameServers: []string{"mijn.host"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &mijnhost.Provider{ApiKey: v["api_key"]}
	}},
	{Name: "mittwald", Label: "mittwald", minTTL: 300, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &mittwald.Provider{APIToken: v["api_token"]}
	}},
	{Name: "muumuu", Label: "Muumuu Domain", minTTL: 300, nameServers: []string{"muumuu-domain.com"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &muumuu.Provider{APIToken: v["api_token"]}
	}},
	{Name: "mythicbeasts", Label: "Mythic Beasts", minTTL: 300, nameServers: []string{"mythic-beasts.com"}, Fields: []Field{
		{Name: "key_id", Label: "Key ID", Required: true},
		{Name: "secret", Label: "Secret", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &mythicbeasts.Provider{KeyID: v["key_id"], Secret: v["secret"]}
	}},
	{Name: "namecheap", Label: "Namecheap", nameServers: []string{"registrar-servers.com"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "user", Label: "User name", Required: true},
		{Name: "client_ip", Label: "This machine's address, as allowed at Namecheap"},
	}, open: func(v map[string]string) provider {
		return &namecheap.Provider{APIKey: v["api_key"], User: v["user"], ClientIP: v["client_ip"]}
	}},
	{Name: "namedotcom", Label: "Name.com", minTTL: 300, nameServers: []string{"name.com"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
		{Name: "user", Label: "User name", Required: true},
	}, open: func(v map[string]string) provider {
		return &namedotcom.Provider{Token: v["api_token"], User: v["user"]}
	}},
	{Name: "nameocean", Label: "NameOcean", minTTL: 300, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &nameocean.Provider{APIKey: v["api_key"]}
	}},
	{Name: "namesilo", Label: "NameSilo", minTTL: 3600, nameServers: []string{"dnsowl.com"}, Fields: []Field{
		{Name: "api_token", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &namesilo.Provider{APIToken: v["api_token"]}
	}},
	{Name: "neoserv", Label: "NEOSERV", minTTL: 300, Fields: []Field{
		{Name: "username", Label: "User name", Required: true},
		{Name: "password", Label: "Password", Secret: true, Required: true},
		{Name: "totp_secret", Label: "Two-factor secret", Secret: true},
	}, open: func(v map[string]string) provider {
		return &neoserv.Provider{Username: v["username"], Password: v["password"], TOTPSecret: v["totp_secret"], DisableSessionCache: true}
	}},
	{Name: "netcup", Label: "netcup", minTTL: 300, nameServers: []string{"netcup.net", "second-dns.de", "third-dns.de"}, Fields: []Field{
		{Name: "customer_number", Label: "Customer number", Required: true},
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "api_password", Label: "API password", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &netcup.Provider{CustomerNumber: v["customer_number"], APIKey: v["api_key"], APIPassword: v["api_password"]}
	}},
	{Name: "netlify", Label: "Netlify", nameServers: []string{"nsone.net"}, Fields: []Field{
		{Name: "personal_access_token", Label: "Personal access token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &netlify.Provider{PersonalAccessToken: v["personal_access_token"]}
	}},
	{Name: "netnod", Label: "Netnod", minTTL: 300, nameServers: []string{"netnod.se"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &netnod.Provider{APIToken: v["api_token"]}
	}},
	{Name: "nfsn", Label: "NearlyFreeSpeech.NET", minTTL: 180, nameServers: []string{"nearlyfreespeech.net"}, Fields: []Field{
		{Name: "login", Label: "User name", Required: true},
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &nfsn.Provider{Login: v["login"], APIKey: v["api_key"]}
	}},
	{Name: "njalla", Label: "Njalla", minTTL: 300, nameServers: []string{"njalla.no", "njalla.in", "njalla.fo"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &njalla.Provider{APIToken: v["api_token"]}
	}},
	{Name: "noderings", Label: "NodeRings", Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
		{Name: "organization_id", Label: "Organisation ID", Required: true},
	}, open: func(v map[string]string) provider {
		return &noderings.Provider{APIToken: v["api_token"], OrganizationID: v["organization_id"]}
	}},
	{Name: "oraclecloud", Label: "Oracle Cloud DNS", nameServers: []string{"oraclecloud.net"}, Fields: []Field{
		{Name: "tenancy_ocid", Label: "Tenancy OCID", Required: true},
		{Name: "user_ocid", Label: "User OCID", Required: true},
		{Name: "fingerprint", Label: "Fingerprint of the key", Required: true},
		{Name: "region", Label: "Region", Required: true},
		{Name: "private_key", Label: "File with the private key", Secret: true, Required: true},
		{Name: "private_key_passphrase", Label: "Passphrase of the key", Secret: true},
		{Name: "compartment_id", Label: "Compartment OCID"},
	}, open: func(v map[string]string) provider {
		return &oraclecloud.Provider{TenancyOCID: v["tenancy_ocid"], UserOCID: v["user_ocid"], Fingerprint: v["fingerprint"], Region: v["region"], PrivateKey: v["private_key"], PrivateKeyPassphrase: v["private_key_passphrase"], CompartmentID: v["compartment_id"]}
	}},
	{Name: "ovh", Label: "OVHcloud", nameServers: []string{"ovh.net", "ovh.ca", "anycast.me"}, Fields: []Field{
		{Name: "endpoint", Label: "API region, such as ovh-eu", Required: true},
		{Name: "application_key", Label: "Application key", Required: true},
		{Name: "application_secret", Label: "Application secret", Secret: true, Required: true},
		{Name: "consumer_key", Label: "Consumer key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &ovh.Provider{Endpoint: v["endpoint"], ApplicationKey: v["application_key"], ApplicationSecret: v["application_secret"], ConsumerKey: v["consumer_key"]}
	}},
	{Name: "parspack", Label: "ParsPack", minTTL: 300, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &parspack.Provider{APIToken: v["api_token"]}
	}},
	{Name: "porkbun", Label: "Porkbun", minTTL: 600, nameServers: []string{"porkbun.com"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "api_secret_key", Label: "Secret API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &porkbun.Provider{APIKey: v["api_key"], APISecretKey: v["api_secret_key"]}
	}},
	{Name: "powerdns", Label: "PowerDNS", Fields: []Field{
		{Name: "server_url", Label: "Address of its API", Required: true},
		{Name: "server_id", Label: "Server ID"},
		{Name: "api_token", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &powerdns.Provider{ServerURL: v["server_url"], ServerID: v["server_id"], APIToken: v["api_token"]}
	}},
	{Name: "pph", Label: "Prepaid-Hoster", minTTL: 300, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &pph.Provider{APIToken: v["api_token"]}
	}},
	{Name: "regery", Label: "Regery", minTTL: 300, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
		{Name: "secret", Label: "API secret", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &libdnsregery.Provider{APIToken: v["api_token"], Secret: v["secret"]}
	}},
	{Name: "regfish", Label: "regfish", minTTL: 300, Fields: []Field{
		{Name: "api_token", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &regfish.Provider{APIToken: v["api_token"]}
	}},
	{Name: "rfc2136", Label: "Your own name server (RFC 2136)", Fields: []Field{
		{Name: "server", Label: "Name server and port", Required: true},
		{Name: "key_name", Label: "Name of the TSIG key", Required: true},
		{Name: "key_alg", Label: "Algorithm of the TSIG key, such as hmac-sha256", Required: true},
		{Name: "key", Label: "TSIG key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &rfc2136.Provider{Server: v["server"], KeyName: v["key_name"], KeyAlg: v["key_alg"], Key: v["key"]}
	}},
	{Name: "route53", Label: "Amazon Route 53", nameServers: []string{".awsdns-"}, Fields: []Field{
		{Name: "access_key_id", Label: "Access key ID", Required: true},
		{Name: "secret_access_key", Label: "Secret access key", Secret: true, Required: true},
		{Name: "session_token", Label: "Session token", Secret: true},
		{Name: "region", Label: "Region"},
		{Name: "hosted_zone_id", Label: "Hosted zone ID"},
	}, open: func(v map[string]string) provider {
		return &route53.Provider{AccessKeyId: v["access_key_id"], SecretAccessKey: v["secret_access_key"], SessionToken: v["session_token"], Region: v["region"], HostedZoneID: v["hosted_zone_id"]}
	}},
	{Name: "scaleway", Label: "Scaleway", nameServers: []string{"scw.cloud"}, Fields: []Field{
		{Name: "secret_key", Label: "Secret key", Secret: true, Required: true},
		{Name: "organization_id", Label: "Organisation ID", Required: true},
	}, open: func(v map[string]string) provider {
		return &scaleway.Provider{SecretKey: v["secret_key"], OrganizationID: v["organization_id"]}
	}},
	{Name: "selectel", Label: "Selectel", nameServers: []string{"selectel.ru", "selectel.org"}, Fields: []Field{
		{Name: "user", Label: "Service user name", Required: true},
		{Name: "password", Label: "Service user password", Secret: true, Required: true},
		{Name: "account_id", Label: "Account ID", Required: true},
		{Name: "project_name", Label: "Project", Required: true},
	}, open: func(v map[string]string) provider {
		return &selectel.Provider{User: v["user"], Password: v["password"], AccountId: v["account_id"], ProjectName: v["project_name"]}
	}},
	{Name: "servercow", Label: "Servercow", minTTL: 120, nameServers: []string{"servercow.de"}, Fields: []Field{
		{Name: "username", Label: "API user name", Required: true},
		{Name: "password", Label: "API password", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &servercow.Provider{Username: v["username"], Password: v["password"]}
	}},
	{Name: "simplydotcom", Label: "Simply.com", minTTL: 300, nameServers: []string{"simply.com"}, Fields: []Field{
		{Name: "account_name", Label: "Account name", Required: true},
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &simplydotcom.Provider{AccountName: v["account_name"], APIKey: v["api_key"]}
	}},
	{Name: "spaceship", Label: "Spaceship", nameServers: []string{"spaceship.net"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "api_secret", Label: "API secret", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &libdnsspaceship.Provider{APIKey: v["api_key"], APISecret: v["api_secret"]}
	}},
	{Name: "tecnocratica", Label: "Tecnocratica", minTTL: 300, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &tecnocratica.Provider{APIToken: v["api_token"]}
	}},
	{Name: "tencentcloud", Label: "Tencent Cloud DNSPod", minTTL: 600, nameServers: []string{"dnspod.net", "dnspod.com"}, Fields: []Field{
		{Name: "secret_id", Label: "Secret ID", Required: true},
		{Name: "secret_key", Label: "Secret key", Secret: true, Required: true},
		{Name: "session_token", Label: "Session token", Secret: true},
		{Name: "region", Label: "Region"},
	}, open: func(v map[string]string) provider {
		return &tencentcloud.Provider{SecretId: v["secret_id"], SecretKey: v["secret_key"], SessionToken: v["session_token"], Region: v["region"]}
	}},
	{Name: "thelittlehost", Label: "The Little Host", minTTL: 300, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &thelittlehost.Provider{APIToken: v["api_token"]}
	}},
	{Name: "timeweb", Label: "Timeweb Cloud", minTTL: 600, nameServers: []string{"timeweb.ru", "timeweb.org"}, Fields: []Field{
		{Name: "api_url", Label: "API address"},
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &timeweb.Provider{ApiURL: v["api_url"], ApiToken: v["api_token"]}
	}},
	{Name: "transip", Label: "TransIP", nameServers: []string{"transip.net", "transip.nl", "transip.eu"}, Fields: []Field{
		{Name: "login", Label: "User name", Required: true},
		{Name: "private_key", Label: "File with the private key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &transip.Provider{AuthLogin: v["login"], PrivateKey: v["private_key"], TokenStorage: "memory"}
	}},
	{Name: "vercel", Label: "Vercel", nameServers: []string{"vercel-dns.com"}, Fields: []Field{
		{Name: "auth_api_token", Label: "API token", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &vercel.Provider{AuthAPIToken: v["auth_api_token"]}
	}},
	{Name: "volcengine", Label: "Volcengine DNS", minTTL: 600, Fields: []Field{
		{Name: "access_key_id", Label: "Access key ID", Required: true},
		{Name: "access_key_secret", Label: "Access key secret", Secret: true, Required: true},
		{Name: "region_id", Label: "Region"},
	}, open: func(v map[string]string) provider {
		return &volcengine.Provider{CredentialInfo: volcengine.CredentialInfo{AccessKeyID: v["access_key_id"], AccessKeySecret: v["access_key_secret"], RegionID: v["region_id"]}}
	}},
	{Name: "vultr", Label: "Vultr", minTTL: 120, nameServers: []string{"vultr.com"}, Fields: []Field{
		{Name: "api_token", Label: "API key", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &vultr.Provider{APIToken: v["api_token"]}
	}},
	{Name: "websupport", Label: "Websupport", minTTL: 600, nameServers: []string{"websupport.sk"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "api_secret", Label: "API secret", Secret: true, Required: true},
		{Name: "service_id", Label: "Number of the domain's service", Required: true},
	}, open: func(v map[string]string) provider {
		return &websupport.Provider{APIKey: v["api_key"], APISecret: v["api_secret"], ServiceID: v["service_id"]}
	}},
	{Name: "wedos", Label: "WEDOS", minTTL: 300, nameServers: []string{"wedos.net", "wedos.eu", "wedos.cz", "wedos.com"}, Fields: []Field{
		{Name: "username", Label: "User name", Required: true},
		{Name: "password", Label: "WAPI password", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &wedos.Provider{Username: v["username"], Password: v["password"]}
	}},
	{Name: "westcn", Label: "West.cn", minTTL: 600, nameServers: []string{"myhostadmin.net"}, Fields: []Field{
		{Name: "username", Label: "User name", Required: true},
		{Name: "api_password", Label: "API password", Secret: true, Required: true},
	}, open: func(v map[string]string) provider {
		return &westcn.Provider{Username: v["username"], APIPassword: v["api_password"]}
	}},
}
