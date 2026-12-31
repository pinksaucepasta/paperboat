package main

// exampleHelpTexts holds examples for commands whose description lives with the command itself. Every command that
// needs an argument has one: the message for a missing argument shows it (missingOperand).
var exampleHelpTexts = map[string]helpText{
	"pb config approve": {Example: `
  pb config approve homelab`},
	"pb config conflict show": {Example: `
  pb config conflict show homelab .zshrc`},
	"pb config conflict resolve": {Example: `
  pb config conflict resolve homelab .zshrc --keep machine
  pb config conflict resolve homelab .zshrc --keep repository`},
	"pb config customize explain": {Example: `
  pb config customize explain -- connect homelab`},
	"pb config customize import": {Example: `
  pb config customize import preferences.json`},
	"pb config force": {Example: `
  pb config force pull homelab
  pb config force push homelab .zshrc --yes`},
	"pb config repository connect": {Example: `
  pb config repository connect https://git.example.com/me/dotfiles.git --name dotfiles`},
	"pb config repository credentials remove": {Example: `
  pb config repository credentials remove dotfiles`},
	"pb config repository credentials set": {Example: `
  pb config repository credentials set dotfiles --file credentials.json`},
	"pb config status-bar set": {Example: `
  pb config status-bar set mode auto
  pb config status-bar set theme dark`},
	"pb config unassign": {Example: `
  pb config unassign homelab`},
	"pb env set": {Example: `
  pb env set API_URL --value-file api-url.txt
  pb env set API_URL`},
	"pb env unset": {Example: `
  pb env unset API_URL
  pb env unset API_URL --yes`},
	"pb env team create": {Example: `
  pb env team create team_abc123`},
	"pb env team grant": {Example: `
  pb env team grant team_abc123 account_abc123`},
	"pb env team reset": {Example: `
  pb env team reset team_abc123`},
	"pb env team revoke": {Example: `
  pb env team revoke team_abc123 --remove account_abc123`},
	"pb env team rotate": {Example: `
  pb env team rotate team_abc123 --yes`},
	"pb env vault create": {Example: `
  pb env vault create staging`},
	"pb env vault delete": {Example: `
  pb env vault delete staging`},
	"pb session join": {Example: `
  pb session join session_abc123
  pb session join https://console.example.com/terminal/session_abc123`},
	"pb session participants": {Example: `
  pb session participants session_abc123`},
	"pb session remove": {Example: `
  pb session remove session_abc123 account_abc123`},
	"pb session share": {Example: `
  pb session share session_abc123 --team acme --member account_abc123 --role viewer
  pb session share session_abc123 --member account_abc123 --role interactive`},
	"pb session unshare": {Example: `
  pb session unshare session_abc123`},
	"pb team activity export": {Example: `
  pb team activity export acme --output activity.csv`},
	"pb account bucket get": {Example: `
  pb account bucket get`},
	"pb account bucket remove": {Example: `
  pb account bucket remove`},
	"pb account bucket set": {Example: `
  pb account bucket set --endpoint https://s3.example.com --region eu-1 --bucket my-files --access-key-id KEYID`},
	"pb team bucket get": {Example: `
  pb team bucket get acme`},
	"pb team bucket remove": {Example: `
  pb team bucket remove acme`},
	"pb team bucket set": {Example: `
  pb team bucket set acme --endpoint https://s3.example.com --region eu-1 --bucket acme-files --access-key-id KEYID`},
	"pb team scim map": {Example: `
  pb team scim map acme Engineering member`},
	"pb team scim token": {Example: `
  pb team scim token acme`},
	"pb team scim status": {Example: `
  pb team scim status acme`},
	"pb team sso enforce": {Example: `
  pb team sso enforce acme on`},
	"pb team sso exempt": {Example: `
  pb team sso exempt acme account_abc123`},
	"pb team sso setup": {Example: `
  pb team sso setup acme`},
	"pb team sso status": {Example: `
  pb team sso status acme`},
}
