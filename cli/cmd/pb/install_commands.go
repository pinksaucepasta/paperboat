package main

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/installline"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

// installerBase is the one install address from server discovery: it serves install.sh to curl and install.ps1 to
// PowerShell (the server itself serves neither; the address redirects to the Latest release's installer assets on GitHub).
func installerBase(discovery clientapi.ClientConfiguration) (string, error) {
	base, err := url.Parse(discovery.InstallerBaseURL)
	if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return "", fmt.Errorf("server discovery does not provide a valid installer URL; ask the server operator to configure installation")
	}
	address := strings.TrimRight(base.String(), "/")
	if !installline.Address(address) {
		return "", fmt.Errorf("server discovery gives an installer address with characters that are not safe in a command; ask the server operator to check it")
	}
	return address, nil
}

// installerVariables name the server an installed pb joins, and that server's version, when it is not the one pb is built for.
func installerVariables(discovery clientapi.ClientConfiguration) ([][2]string, error) {
	if discovery.InstallerServerURL == "" {
		return nil, nil
	}
	server, err := config.NormalizeServerURL(discovery.InstallerServerURL)
	if err != nil || !installline.Address(server) {
		return nil, fmt.Errorf("server discovery does not provide a valid server address for the installer; ask the server operator to check its public address")
	}
	variables := [][2]string{{"PB_SERVER", server}}
	if releaseindex.IsVersion(discovery.InstallerVersion) {
		variables = append(variables, [2]string{"PB_VERSION", discovery.InstallerVersion})
	}
	return variables, nil
}

// posixInstallCommand is the Linux/macOS one-liner. Variables go on `sh`, the reader of the script, not on curl.
func posixInstallCommand(base string, variables ...[2]string) string {
	command := "curl -fsSL " + base + " | "
	for _, v := range variables {
		command += v[0] + "='" + v[1] + "' "
	}
	return command + "sh"
}

// windowsInstallCommand is the PowerShell one-liner (it is not for Command Prompt: it sets $env: variables).
func windowsInstallCommand(base string, variables ...[2]string) string {
	command := ""
	for _, v := range variables {
		command += "$env:" + v[0] + "='" + v[1] + "'; "
	}
	return command + "irm " + base + " | iex"
}

// enrollmentVariables are the environment variables that carry an enrollment token (and optional machine name) to the installers.
func enrollmentVariables(token, name string) [][2]string {
	variables := [][2]string{{"PB_TOKEN", token}}
	if name != "" {
		variables = append(variables, [2]string{"PB_NAME", name})
	}
	return variables
}
