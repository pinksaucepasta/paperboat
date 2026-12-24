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
	hetzner "github.com/libdns/hetzner/v2"
	"github.com/libdns/hosterby"
	"github.com/libdns/httpnet"
	"github.com/libdns/huaweicloud"
	"github.com/libdns/infomaniak"
	"github.com/libdns/inwx"
	"github.com/libdns/ionos"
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
	vultr "github.com/libdns/vultr/v2"
	"github.com/libdns/wedos"
	"github.com/libdns/westcn"
)

// openers are the modules of companies.All, by name. A program that only checks settings imports companies instead: the modules bring
// the kits of AWS, Azure and Google, tens of megabytes.
var openers = map[string]func(map[string]string) provider{
	"alidns": func(v map[string]string) provider {
		return &alidns.Provider{CredentialInfo: alidns.CredentialInfo{AccessKeyID: v["access_key_id"], AccessKeySecret: v["access_key_secret"], RegionID: v["region_id"], SecurityToken: v["security_token"]}}
	},
	"all-inkl": func(v map[string]string) provider {
		return &allinkl.Provider{KasUsername: v["kas_username"], KasPassword: v["kas_password"]}
	},
	"arvancloud": func(v map[string]string) provider {
		return &arvancloud.Provider{AuthAPIKey: v["auth_api_key"]}
	},
	"autodns": func(v map[string]string) provider {
		return autodns.NewWithDefaults(v["username"], v["password"])
	},
	"azure": func(v map[string]string) provider {
		return &azure.Provider{SubscriptionId: v["subscription_id"], ResourceGroupName: v["resource_group_name"], TenantId: v["tenant_id"], ClientId: v["client_id"], ClientSecret: v["client_secret"]}
	},
	"binarylane": func(v map[string]string) provider {
		return &binarylane.Provider{APIToken: v["api_token"]}
	},
	"bluecat": func(v map[string]string) provider {
		return &bluecat.Provider{ServerURL: v["server_url"], Username: v["username"], Password: v["password"], ConfigurationName: v["configuration_name"], ViewName: v["view_name"]}
	},
	"bunny": func(v map[string]string) provider {
		return &bunny.Provider{AccessKey: v["access_key"]}
	},
	"cloudflare": func(v map[string]string) provider {
		return &cloudflare.Provider{APIToken: v["api_token"], ZoneToken: v["zone_token"]}
	},
	"cloudns": func(v map[string]string) provider {
		return &cloudns.Provider{AuthId: v["auth_id"], SubAuthId: v["sub_auth_id"], AuthPassword: v["auth_password"]}
	},
	"connbyte": func(v map[string]string) provider {
		return &connbyte.Provider{APIToken: v["api_token"]}
	},
	"conoha": func(v map[string]string) provider {
		return &conohav3.Provider{APITenantID: v["api_tenant_id"], APIUserID: v["api_user_id"], APIPassword: v["api_password"], Region: v["region"]}
	},
	"desec": func(v map[string]string) provider {
		return &desec.Provider{Token: v["token"]}
	},
	"digitalocean": func(v map[string]string) provider {
		return &digitalocean.Provider{APIToken: v["auth_token"]}
	},
	"dinahosting": func(v map[string]string) provider {
		return &dinahosting.Provider{Username: v["username"], Password: v["password"]}
	},
	"directadmin": func(v map[string]string) provider {
		return &directadmin.Provider{ServerURL: v["host"], User: v["user"], LoginKey: v["login_key"]}
	},
	"dnsexit": func(v map[string]string) provider {
		return &dnsexit.Provider{APIKey: v["api_key"]}
	},
	"dnsimple": func(v map[string]string) provider {
		return &dnsimple.Provider{APIAccessToken: v["api_access_token"], AccountID: v["account_id"]}
	},
	"dnsmadeeasy": func(v map[string]string) provider {
		return &dnsmadeeasy.Provider{APIKey: v["api_key"], SecretKey: v["secret_key"]}
	},
	"dnsupdate": func(v map[string]string) provider {
		return &dnsupdate.Provider{Addr: v["addr"], TSIG: v["tsig"]}
	},
	"domainchief": func(v map[string]string) provider {
		return &domainchief.Provider{APIToken: v["api_token"]}
	},
	"domainnameshop": func(v map[string]string) provider {
		return &domainnameshop.Provider{APIToken: v["api_token"], APISecret: v["api_secret"]}
	},
	"dynu": func(v map[string]string) provider {
		return &dynu.Provider{APIToken: v["api_token"], OwnDomain: v["own_domain"]}
	},
	"dynv6": func(v map[string]string) provider {
		return &dynv6.Provider{Token: v["token"]}
	},
	"easydns": func(v map[string]string) provider {
		return &easydns.Provider{APIToken: v["api_token"], APIKey: v["api_key"]}
	},
	"edgeone": func(v map[string]string) provider {
		return &edgeone.Provider{SecretId: v["secret_id"], SecretKey: v["secret_key"], SessionToken: v["session_token"], Region: v["region"]}
	},
	"enum": func(v map[string]string) provider {
		return &enum.Provider{APIKey: v["api_key"], ProjectID: v["project_id"]}
	},
	"gandi": func(v map[string]string) provider {
		return &gandi.Provider{BearerToken: v["bearer_token"], SharingId: v["sharing_id"]}
	},
	"gcore": func(v map[string]string) provider {
		return &gcore.Provider{APIKey: v["api_key"]}
	},
	"glesys": func(v map[string]string) provider {
		return &glesys.Provider{Project: v["project"], APIKey: v["api_key"]}
	},
	"godaddy": func(v map[string]string) provider {
		return goDaddy{&godaddy.Provider{APIToken: v["api_token"]}}
	},
	"googleclouddns": func(v map[string]string) provider {
		return &googleclouddns.Provider{Project: v["gcp_project"], ServiceAccountJSON: v["gcp_application_default"]}
	},
	"hetzner": func(v map[string]string) provider {
		return &hetzner.Provider{APIToken: v["api_token"]}
	},
	"hosterby": func(v map[string]string) provider {
		return &hosterby.Provider{AccessKey: v["access_key"], SecretKey: v["secret_key"]}
	},
	"httpnet": func(v map[string]string) provider {
		return &httpnet.Provider{AuthToken: v["auth_token"]}
	},
	"huaweicloud": func(v map[string]string) provider {
		return &huaweicloud.Provider{AccessKeyId: v["access_key_id"], SecretAccessKey: v["secret_access_key"], RegionId: v["region_id"]}
	},
	"infomaniak": func(v map[string]string) provider {
		return &infomaniak.Provider{APIToken: v["api_token"]}
	},
	"inwx": func(v map[string]string) provider {
		return &inwx.Provider{Username: v["username"], Password: v["password"], SharedSecret: v["shared_secret"]}
	},
	"ionos": func(v map[string]string) provider {
		return &ionos.Provider{AuthAPIToken: v["auth_api_token"]}
	},
	"linode": func(v map[string]string) provider {
		return openLinode(v["api_token"])
	},
	"loopia": func(v map[string]string) provider {
		return &loopia.Provider{Username: v["username"], Password: v["password"], Customer: v["customer"]}
	},
	"luadns": func(v map[string]string) provider {
		return &luadns.Provider{Email: v["email"], APIKey: v["api_key"]}
	},
	"mailinabox": func(v map[string]string) provider {
		return &mailinabox.Provider{APIURL: v["api_url"], EmailAddress: v["email_address"], Password: v["password"], TOTPSecret: v["totp_secret"]}
	},
	"metaname": func(v map[string]string) provider {
		return &metaname.Provider{APIKey: v["api_key"], AccountReference: v["account_reference"]}
	},
	"mijnhost": func(v map[string]string) provider {
		return &mijnhost.Provider{ApiKey: v["api_key"]}
	},
	"mittwald": func(v map[string]string) provider {
		return &mittwald.Provider{APIToken: v["api_token"]}
	},
	"muumuu": func(v map[string]string) provider {
		return &muumuu.Provider{APIToken: v["api_token"]}
	},
	"mythicbeasts": func(v map[string]string) provider {
		return &mythicbeasts.Provider{KeyID: v["key_id"], Secret: v["secret"]}
	},
	"namecheap": func(v map[string]string) provider {
		return &namecheap.Provider{APIKey: v["api_key"], User: v["user"], ClientIP: v["client_ip"]}
	},
	"namedotcom": func(v map[string]string) provider {
		return &namedotcom.Provider{Token: v["api_token"], User: v["user"]}
	},
	"nameocean": func(v map[string]string) provider {
		return &nameocean.Provider{APIKey: v["api_key"]}
	},
	"namesilo": func(v map[string]string) provider {
		return &namesilo.Provider{APIToken: v["api_token"]}
	},
	"neoserv": func(v map[string]string) provider {
		return &neoserv.Provider{Username: v["username"], Password: v["password"], TOTPSecret: v["totp_secret"], DisableSessionCache: true}
	},
	"netcup": func(v map[string]string) provider {
		return &netcup.Provider{CustomerNumber: v["customer_number"], APIKey: v["api_key"], APIPassword: v["api_password"]}
	},
	"netlify": func(v map[string]string) provider {
		return &netlify.Provider{PersonalAccessToken: v["personal_access_token"]}
	},
	"netnod": func(v map[string]string) provider {
		return &netnod.Provider{APIToken: v["api_token"]}
	},
	"nfsn": func(v map[string]string) provider {
		return &nfsn.Provider{Login: v["login"], APIKey: v["api_key"]}
	},
	"njalla": func(v map[string]string) provider {
		return &njalla.Provider{APIToken: v["api_token"]}
	},
	"noderings": func(v map[string]string) provider {
		return &noderings.Provider{APIToken: v["api_token"], OrganizationID: v["organization_id"]}
	},
	"oraclecloud": func(v map[string]string) provider {
		return &oraclecloud.Provider{TenancyOCID: v["tenancy_ocid"], UserOCID: v["user_ocid"], Fingerprint: v["fingerprint"], Region: v["region"], PrivateKey: v["private_key"], PrivateKeyPassphrase: v["private_key_passphrase"], CompartmentID: v["compartment_id"]}
	},
	"ovh": func(v map[string]string) provider {
		return &ovh.Provider{Endpoint: v["endpoint"], ApplicationKey: v["application_key"], ApplicationSecret: v["application_secret"], ConsumerKey: v["consumer_key"]}
	},
	"parspack": func(v map[string]string) provider {
		return &parspack.Provider{APIToken: v["api_token"]}
	},
	"porkbun": func(v map[string]string) provider {
		return &porkbun.Provider{APIKey: v["api_key"], APISecretKey: v["api_secret_key"]}
	},
	"powerdns": func(v map[string]string) provider {
		return &powerdns.Provider{ServerURL: v["server_url"], ServerID: v["server_id"], APIToken: v["api_token"]}
	},
	"regfish": func(v map[string]string) provider {
		return &regfish.Provider{APIToken: v["api_token"]}
	},
	"rfc2136": func(v map[string]string) provider {
		return &rfc2136.Provider{Server: v["server"], KeyName: v["key_name"], KeyAlg: v["key_alg"], Key: v["key"]}
	},
	"route53": func(v map[string]string) provider {
		return &route53.Provider{AccessKeyId: v["access_key_id"], SecretAccessKey: v["secret_access_key"], SessionToken: v["session_token"], Region: v["region"], HostedZoneID: v["hosted_zone_id"]}
	},
	"scaleway": func(v map[string]string) provider {
		return &scaleway.Provider{SecretKey: v["secret_key"], OrganizationID: v["organization_id"]}
	},
	"selectel": func(v map[string]string) provider {
		return &selectel.Provider{User: v["user"], Password: v["password"], AccountId: v["account_id"], ProjectName: v["project_name"]}
	},
	"servercow": func(v map[string]string) provider {
		return &servercow.Provider{Username: v["username"], Password: v["password"]}
	},
	"simplydotcom": func(v map[string]string) provider {
		return &simplydotcom.Provider{AccountName: v["account_name"], APIKey: v["api_key"]}
	},
	"spaceship": func(v map[string]string) provider {
		return &libdnsspaceship.Provider{APIKey: v["api_key"], APISecret: v["api_secret"]}
	},
	"tecnocratica": func(v map[string]string) provider {
		return &tecnocratica.Provider{APIToken: v["api_token"]}
	},
	"tencentcloud": func(v map[string]string) provider {
		return &tencentcloud.Provider{SecretId: v["secret_id"], SecretKey: v["secret_key"], SessionToken: v["session_token"], Region: v["region"]}
	},
	"thelittlehost": func(v map[string]string) provider {
		return &thelittlehost.Provider{APIToken: v["api_token"]}
	},
	"timeweb": func(v map[string]string) provider {
		return &timeweb.Provider{ApiURL: v["api_url"], ApiToken: v["api_token"]}
	},
	"transip": func(v map[string]string) provider {
		return &transip.Provider{AuthLogin: v["login"], PrivateKey: v["private_key"], TokenStorage: "memory"}
	},
	"vercel": func(v map[string]string) provider {
		return &vercel.Provider{AuthAPIToken: v["auth_api_token"]}
	},
	"vultr": func(v map[string]string) provider {
		return &vultr.Provider{APIToken: v["api_token"]}
	},
	"wedos": func(v map[string]string) provider {
		return &wedos.Provider{Username: v["username"], Password: v["password"]}
	},
	"westcn": func(v map[string]string) provider {
		return &westcn.Provider{Username: v["username"], APIPassword: v["api_password"]}
	},
}
