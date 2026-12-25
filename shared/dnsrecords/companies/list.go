package companies

// all are the libdns modules that can add, read and delete address and TXT records. Not here: acmedns (no address
// records), dode, ednsde and nanelo (cannot read), he (reads only the zone's own name, holds one record of a type, and "deletes" by
// writing another), volcengine (adds a record at another name than the given one), websupport (ignores every record it is given),
// pph (built on a module without a licence), regery (ends the whole program when a request fails), unifi (does not check whom it
// sends the key to), cert-manager (no company) and modules on the interface before libdns 1.0. MinTTL comes from the module or from lego.
var all = []Company{
	{Name: "alidns", Label: "Alibaba Cloud DNS", MinTTL: 600, NameServers: []string{"alidns.com", "hichina.com"}, Fields: []Field{
		{Name: "access_key_id", Label: "Access key ID", Required: true},
		{Name: "access_key_secret", Label: "Access key secret", Secret: true, Required: true},
		{Name: "region_id", Label: "Region"},
		{Name: "security_token", Label: "Security token", Secret: true},
	}},
	{Name: "all-inkl", Label: "ALL-INKL", MinTTL: 600, NameServers: []string{"kasserver.com"}, Fields: []Field{
		{Name: "kas_username", Label: "KAS user name", Required: true},
		{Name: "kas_password", Label: "KAS password", Secret: true, Required: true},
	}},
	{Name: "arvancloud", Label: "ArvanCloud", MinTTL: 600, NameServers: []string{"arvancdn.ir", "arvancdn.com"}, Fields: []Field{
		{Name: "auth_api_key", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "autodns", Label: "AutoDNS (InterNetX)", MinTTL: 600, NameServers: []string{"ns14.net"}, Fields: []Field{
		{Name: "username", Label: "User name", Required: true},
		{Name: "password", Label: "Password", Secret: true, Required: true},
	}},
	{Name: "azure", Label: "Azure DNS", NameServers: []string{"azure-dns.com", "azure-dns.net", "azure-dns.org", "azure-dns.info"}, Fields: []Field{
		{Name: "subscription_id", Label: "Subscription ID", Required: true},
		{Name: "resource_group_name", Label: "Resource group", Required: true},
		{Name: "tenant_id", Label: "Directory (tenant) ID", Required: true},
		{Name: "client_id", Label: "Application (client) ID", Required: true},
		{Name: "client_secret", Label: "Client secret", Secret: true, Required: true},
	}},
	{Name: "binarylane", Label: "BinaryLane", MinTTL: 3600, NameServers: []string{"binarylane.com.au"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "bluecat", Label: "BlueCat Address Manager", Fields: []Field{
		{Name: "server_url", Label: "Server address", Required: true},
		{Name: "username", Label: "User name", Required: true},
		{Name: "password", Label: "Password", Secret: true, Required: true},
		{Name: "configuration_name", Label: "Configuration", Required: true},
		{Name: "view_name", Label: "View", Required: true},
	}},
	{Name: "bunny", Label: "bunny.net", NameServers: []string{"bunny.net"}, Fields: []Field{
		{Name: "access_key", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "cloudflare", Label: "Cloudflare", ExactDelete: true, NameServers: []string{"cloudflare.com"}, Fields: []Field{
		{Name: "api_token", Label: "API token (Zone / DNS / Edit and Zone / Zone / Read)", Secret: true, Required: true},
		{Name: "zone_token", Label: "Second token that may read the zones, when the first may not", Secret: true},
	}},
	{Name: "cloudns", Label: "ClouDNS", NameServers: []string{"cloudns.net", "cloudns.uk"}, Fields: []Field{
		{Name: "auth_id", Label: "API user ID"},
		{Name: "sub_auth_id", Label: "API sub-user ID"},
		{Name: "auth_password", Label: "API password", Secret: true, Required: true},
	}},
	{Name: "connbyte", Label: "ConnByte", Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "conoha", Label: "ConoHa", NameServers: []string{"conoha.io"}, Fields: []Field{
		{Name: "api_tenant_id", Label: "Tenant ID", Required: true},
		{Name: "api_user_id", Label: "API user ID", Required: true},
		{Name: "api_password", Label: "API password", Secret: true, Required: true},
		{Name: "region", Label: "Region"},
	}},
	{Name: "desec", Label: "deSEC", MinTTL: 3600, NameServers: []string{"desec.io", "desec.org"}, Fields: []Field{
		{Name: "token", Label: "Token", Secret: true, Required: true},
	}},
	{Name: "digitalocean", Label: "DigitalOcean", NameServers: []string{"digitalocean.com"}, Fields: []Field{
		{Name: "auth_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "dinahosting", Label: "Dinahosting", MinTTL: 300, NameServers: []string{"dinahosting.com"}, Fields: []Field{
		{Name: "username", Label: "User name", Required: true},
		{Name: "password", Label: "Password", Secret: true, Required: true},
	}},
	{Name: "directadmin", Label: "DirectAdmin", MinTTL: 300, Fields: []Field{
		{Name: "host", Label: "Server address", Required: true},
		{Name: "user", Label: "User name", Required: true},
		{Name: "login_key", Label: "Login key", Secret: true, Required: true},
	}},
	{Name: "dnsexit", Label: "DNSExit", MinTTL: 300, NameServers: []string{"dnsexit.com"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "dnsimple", Label: "DNSimple", NameServers: []string{"dnsimple.com", "dnsimple-edge.com", "dnsimple-edge.net", "dnsimple-edge.org"}, Fields: []Field{
		{Name: "api_access_token", Label: "API access token", Secret: true, Required: true},
		{Name: "account_id", Label: "Account ID"},
	}},
	{Name: "dnsmadeeasy", Label: "DNS Made Easy", MinTTL: 120, NameServers: []string{"dnsmadeeasy.com"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "secret_key", Label: "Secret key", Secret: true, Required: true},
	}},
	{Name: "dnsupdate", Label: "DNS UPDATE with one TSIG line", Fields: []Field{
		{Name: "addr", Label: "Name server and port", Required: true},
		{Name: "tsig", Label: "TSIG key as algorithm:name:secret", Secret: true, Required: true},
	}},
	{Name: "domainchief", Label: "Domain Chief", MinTTL: 300, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "domainnameshop", Label: "Domeneshop", MinTTL: 120, NameServers: []string{"hyp.net"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
		{Name: "api_secret", Label: "API secret", Secret: true, Required: true},
	}},
	{Name: "dynu", Label: "Dynu", MinTTL: 300, NameServers: []string{"dynu.com"}, Fields: []Field{
		{Name: "api_token", Label: "API key", Secret: true, Required: true},
		{Name: "own_domain", Label: "Domain, when it is one of Dynu's own"},
	}},
	{Name: "dynv6", Label: "dynv6", NameServers: []string{"dynv6.com"}, Fields: []Field{
		{Name: "token", Label: "HTTP token", Secret: true, Required: true},
	}},
	{Name: "easydns", Label: "easyDNS", MinTTL: 300, NameServers: []string{"easydns.com", "easydns.net", "easydns.org"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "edgeone", Label: "Tencent EdgeOne", MinTTL: 300, Fields: []Field{
		{Name: "secret_id", Label: "Secret ID", Required: true},
		{Name: "secret_key", Label: "Secret key", Secret: true, Required: true},
		{Name: "session_token", Label: "Session token", Secret: true},
		{Name: "region", Label: "Region"},
	}},
	{Name: "enum", Label: "enum", MinTTL: 300, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "project_id", Label: "Project ID"},
	}},
	{Name: "gandi", Label: "Gandi", MinTTL: 300, NameServers: []string{"gandi.net"}, Fields: []Field{
		{Name: "bearer_token", Label: "Personal access token", Secret: true, Required: true},
		{Name: "sharing_id", Label: "Organisation (sharing) ID"},
	}},
	{Name: "gcore", Label: "Gcore", MinTTL: 120, NameServers: []string{"gcorelabs.net", "gcdn.services"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "glesys", Label: "GleSYS", MinTTL: 300, NameServers: []string{"namesystem.se"}, Fields: []Field{
		{Name: "project", Label: "Project", Required: true},
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "godaddy", Label: "GoDaddy", MinTTL: 600, NameServers: []string{"domaincontrol.com"}, Fields: []Field{
		{Name: "api_token", Label: "API key and secret as key:secret", Secret: true, Required: true},
	}},
	{Name: "googleclouddns", Label: "Google Cloud DNS", NameServers: []string{"googledomains.com"}, Fields: []Field{
		{Name: "gcp_project", Label: "Project ID", Required: true},
		{Name: "gcp_application_default", Label: "File with the service account's JSON key", Secret: true, Required: true},
	}},
	{Name: "hetzner", Label: "Hetzner", NameServers: []string{"hetzner.com", "hetzner.de"}, Fields: []Field{
		{Name: "api_token", Label: "API token of the project in Hetzner Console", Secret: true, Required: true},
	}},
	{Name: "hosterby", Label: "hoster.by", MinTTL: 600, NameServers: []string{"hoster.by"}, Fields: []Field{
		{Name: "access_key", Label: "Access key", Required: true},
		{Name: "secret_key", Label: "Secret key", Secret: true, Required: true},
	}},
	{Name: "httpnet", Label: "http.net", Fields: []Field{
		{Name: "auth_token", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "huaweicloud", Label: "Huawei Cloud DNS", MinTTL: 300, NameServers: []string{"huaweicloud-dns.com", "huaweicloud-dns.cn", "huaweicloud-dns.net", "huaweicloud-dns.org"}, Fields: []Field{
		{Name: "access_key_id", Label: "Access key ID", Required: true},
		{Name: "secret_access_key", Label: "Secret access key", Secret: true, Required: true},
		{Name: "region_id", Label: "Region"},
	}},
	{Name: "infomaniak", Label: "Infomaniak", MinTTL: 300, NameServers: []string{"infomaniak.ch", "infomaniak.com"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "inwx", Label: "INWX", MinTTL: 300, NameServers: []string{"inwx.de", "inwx.eu", "inwx.com"}, Fields: []Field{
		{Name: "username", Label: "User name", Required: true},
		{Name: "password", Label: "Password", Secret: true, Required: true},
		{Name: "shared_secret", Label: "Two-factor secret", Secret: true},
	}},
	{Name: "ionos", Label: "IONOS", MinTTL: 300, NameServers: []string{"ui-dns.com", "ui-dns.de", "ui-dns.org", "ui-dns.biz"}, Fields: []Field{
		{Name: "auth_api_token", Label: "API key as prefix.secret", Secret: true, Required: true},
	}},
	{Name: "linode", Label: "Linode (Akamai)", MinTTL: 300, NameServers: []string{"linode.com"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "loopia", Label: "Loopia", MinTTL: 300, NameServers: []string{"loopia.se"}, Fields: []Field{
		{Name: "username", Label: "API user name", Required: true},
		{Name: "password", Label: "API password", Secret: true, Required: true},
		{Name: "customer", Label: "Customer number"},
	}},
	{Name: "luadns", Label: "LuaDNS", MinTTL: 300, NameServers: []string{"luadns.net"}, Fields: []Field{
		{Name: "email", Label: "E-mail address", Required: true},
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "mailinabox", Label: "Mail-in-a-Box", MinTTL: 300, Fields: []Field{
		{Name: "api_url", Label: "API address", Required: true},
		{Name: "email_address", Label: "E-mail address", Required: true},
		{Name: "password", Label: "Password", Secret: true, Required: true},
		{Name: "totp_secret", Label: "Two-factor secret", Secret: true},
	}},
	{Name: "metaname", Label: "Metaname", MinTTL: 300, NameServers: []string{"metaname.net"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "account_reference", Label: "Account reference", Required: true},
	}},
	{Name: "mijnhost", Label: "mijn.host", WholeZone: true, MinTTL: 300, NameServers: []string{"mijn.host"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "mittwald", Label: "mittwald", MinTTL: 300, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "muumuu", Label: "Muumuu Domain", MinTTL: 300, NameServers: []string{"muumuu-domain.com"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "mythicbeasts", Label: "Mythic Beasts", MinTTL: 300, NameServers: []string{"mythic-beasts.com"}, Fields: []Field{
		{Name: "key_id", Label: "Key ID", Required: true},
		{Name: "secret", Label: "Secret", Secret: true, Required: true},
	}},
	{Name: "namecheap", Label: "Namecheap", WholeZone: true, NameServers: []string{"registrar-servers.com"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "user", Label: "User name", Required: true},
		{Name: "client_ip", Label: "This machine's address, as allowed at Namecheap"},
	}},
	{Name: "namedotcom", Label: "Name.com", MinTTL: 300, NameServers: []string{"name.com"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
		{Name: "user", Label: "User name", Required: true},
	}},
	{Name: "nameocean", Label: "NameOcean", MinTTL: 300, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "namesilo", Label: "NameSilo", MinTTL: 3600, NameServers: []string{"dnsowl.com"}, Fields: []Field{
		{Name: "api_token", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "neoserv", Label: "NEOSERV", MinTTL: 300, Fields: []Field{
		{Name: "username", Label: "User name", Required: true},
		{Name: "password", Label: "Password", Secret: true, Required: true},
		{Name: "totp_secret", Label: "Two-factor secret", Secret: true},
	}},
	{Name: "netcup", Label: "netcup", MinTTL: 300, NameServers: []string{"netcup.net", "second-dns.de", "third-dns.de"}, Fields: []Field{
		{Name: "customer_number", Label: "Customer number", Required: true},
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "api_password", Label: "API password", Secret: true, Required: true},
	}},
	{Name: "netlify", Label: "Netlify", NameServers: []string{"nsone.net"}, Fields: []Field{
		{Name: "personal_access_token", Label: "Personal access token", Secret: true, Required: true},
	}},
	{Name: "netnod", Label: "Netnod", MinTTL: 300, NameServers: []string{"netnod.se"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "nfsn", Label: "NearlyFreeSpeech.NET", MinTTL: 180, NameServers: []string{"nearlyfreespeech.net"}, Fields: []Field{
		{Name: "login", Label: "User name", Required: true},
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "njalla", Label: "Njalla", MinTTL: 300, NameServers: []string{"njalla.no", "njalla.in", "njalla.fo"}, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "noderings", Label: "NodeRings", Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
		{Name: "organization_id", Label: "Organisation ID", Required: true},
	}},
	{Name: "oraclecloud", Label: "Oracle Cloud DNS", NameServers: []string{"oraclecloud.net"}, Fields: []Field{
		{Name: "tenancy_ocid", Label: "Tenancy OCID", Required: true},
		{Name: "user_ocid", Label: "User OCID", Required: true},
		{Name: "fingerprint", Label: "Fingerprint of the key", Required: true},
		{Name: "region", Label: "Region", Required: true},
		{Name: "private_key", Label: "File with the private key", Secret: true, Required: true},
		{Name: "private_key_passphrase", Label: "Passphrase of the key", Secret: true},
		{Name: "compartment_id", Label: "Compartment OCID"},
	}},
	{Name: "ovh", Label: "OVHcloud", NameServers: []string{"ovh.net", "ovh.ca", "anycast.me"}, Fields: []Field{
		{Name: "endpoint", Label: "API region, such as ovh-eu", Required: true},
		{Name: "application_key", Label: "Application key", Required: true},
		{Name: "application_secret", Label: "Application secret", Secret: true, Required: true},
		{Name: "consumer_key", Label: "Consumer key", Secret: true, Required: true},
	}},
	{Name: "parspack", Label: "ParsPack", MinTTL: 300, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "porkbun", Label: "Porkbun", MinTTL: 600, NameServers: []string{"porkbun.com"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "api_secret_key", Label: "Secret API key", Secret: true, Required: true},
	}},
	{Name: "powerdns", Label: "PowerDNS", Fields: []Field{
		{Name: "server_url", Label: "Address of its API", Required: true},
		{Name: "server_id", Label: "Server ID"},
		{Name: "api_token", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "regfish", Label: "regfish", MinTTL: 300, Fields: []Field{
		{Name: "api_token", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "rfc2136", Label: "Your own name server (RFC 2136)", Fields: []Field{
		{Name: "server", Label: "Name server and port", Required: true},
		{Name: "key_name", Label: "Name of the TSIG key", Required: true},
		{Name: "key_alg", Label: "Algorithm of the TSIG key, such as hmac-sha256", Required: true},
		{Name: "key", Label: "TSIG key", Secret: true, Required: true},
	}},
	{Name: "route53", Label: "Amazon Route 53", NameServers: []string{".awsdns-"}, Fields: []Field{
		{Name: "access_key_id", Label: "Access key ID", Required: true},
		{Name: "secret_access_key", Label: "Secret access key", Secret: true, Required: true},
		{Name: "session_token", Label: "Session token", Secret: true},
		{Name: "region", Label: "Region"},
		{Name: "hosted_zone_id", Label: "Hosted zone ID"},
	}},
	{Name: "scaleway", Label: "Scaleway", NameServers: []string{"scw.cloud"}, Fields: []Field{
		{Name: "secret_key", Label: "Secret key", Secret: true, Required: true},
		{Name: "organization_id", Label: "Organisation ID", Required: true},
	}},
	{Name: "selectel", Label: "Selectel", NameServers: []string{"selectel.ru", "selectel.org"}, Fields: []Field{
		{Name: "user", Label: "Service user name", Required: true},
		{Name: "password", Label: "Service user password", Secret: true, Required: true},
		{Name: "account_id", Label: "Account ID", Required: true},
		{Name: "project_name", Label: "Project", Required: true},
	}},
	{Name: "servercow", Label: "Servercow", MinTTL: 120, NameServers: []string{"servercow.de"}, Fields: []Field{
		{Name: "username", Label: "API user name", Required: true},
		{Name: "password", Label: "API password", Secret: true, Required: true},
	}},
	{Name: "simplydotcom", Label: "Simply.com", MinTTL: 300, NameServers: []string{"simply.com"}, Fields: []Field{
		{Name: "account_name", Label: "Account name", Required: true},
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "spaceship", Label: "Spaceship", NameServers: []string{"spaceship.net"}, Fields: []Field{
		{Name: "api_key", Label: "API key", Secret: true, Required: true},
		{Name: "api_secret", Label: "API secret", Secret: true, Required: true},
	}},
	{Name: "tecnocratica", Label: "Tecnocratica", MinTTL: 300, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "tencentcloud", Label: "Tencent Cloud DNSPod", MinTTL: 600, NameServers: []string{"dnspod.net", "dnspod.com"}, Fields: []Field{
		{Name: "secret_id", Label: "Secret ID", Required: true},
		{Name: "secret_key", Label: "Secret key", Secret: true, Required: true},
		{Name: "session_token", Label: "Session token", Secret: true},
		{Name: "region", Label: "Region"},
	}},
	{Name: "thelittlehost", Label: "The Little Host", MinTTL: 300, Fields: []Field{
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "timeweb", Label: "Timeweb Cloud", MinTTL: 600, NameServers: []string{"timeweb.ru", "timeweb.org"}, Fields: []Field{
		{Name: "api_url", Label: "API address"},
		{Name: "api_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "transip", Label: "TransIP", NameServers: []string{"transip.net", "transip.nl", "transip.eu"}, Fields: []Field{
		{Name: "login", Label: "User name", Required: true},
		{Name: "private_key", Label: "File with the private key", Secret: true, Required: true},
	}},
	{Name: "vercel", Label: "Vercel", NameServers: []string{"vercel-dns.com"}, Fields: []Field{
		{Name: "auth_api_token", Label: "API token", Secret: true, Required: true},
	}},
	{Name: "vultr", Label: "Vultr", MinTTL: 120, NameServers: []string{"vultr.com"}, Fields: []Field{
		{Name: "api_token", Label: "API key", Secret: true, Required: true},
	}},
	{Name: "wedos", Label: "WEDOS", MinTTL: 300, NameServers: []string{"wedos.net", "wedos.eu", "wedos.cz", "wedos.com"}, Fields: []Field{
		{Name: "username", Label: "User name", Required: true},
		{Name: "password", Label: "WAPI password", Secret: true, Required: true},
	}},
	{Name: "westcn", Label: "West.cn", MinTTL: 600, NameServers: []string{"myhostadmin.net"}, Fields: []Field{
		{Name: "username", Label: "User name", Required: true},
		{Name: "api_password", Label: "API password", Secret: true, Required: true},
	}},
}
