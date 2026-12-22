package privateproxyconfig

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

// Browser is what the system proxy setting of this OS user makes browsers do.
type Browser string

const (
	BrowserPaperboat Browser = "paperboat"   // Paperboat's PAC is set
	BrowserOther     Browser = "other_proxy" // another proxy or PAC is in use, and stays
	BrowserNoDesktop Browser = "no_desktop"  // no desktop setting Paperboat knows (Linux without a GNOME-family session)
	BrowserUnset     Browser = "not_set"
)

// adapterBrowser reads the setting through an adapter bound to the current user; set reports an automatic proxy in a
// snapshot that is not another program's.
func adapterBrowser(ctx context.Context, adapter Adapter, set func(json.RawMessage) (bool, error)) (Browser, error) {
	snapshot, err := adapter.Snapshot(ctx)
	if UnsupportedOnly(err) {
		return BrowserNoDesktop, nil
	}
	if err != nil {
		return "", err
	}
	if other, err := adapter.Other(snapshot); err != nil {
		return "", err
	} else if other {
		return BrowserOther, nil
	}
	if own, err := set(snapshot); err != nil {
		return "", err
	} else if own {
		return BrowserPaperboat, nil
	}
	return BrowserUnset, nil
}

// scutilBrowser reads `scutil --proxy`, which shows the settings of the network service in use.
func scutilBrowser(output string) Browser {
	set := map[string]string{}
	for _, line := range strings.Split(output, "\n") {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), " : "); ok && set[key] == "" {
			set[key] = value
		}
		if strings.Contains(line, "__SCOPED__") { // per-interface copies follow
			break
		}
	}
	switch {
	case set["ProxyAutoConfigEnable"] == "1" && httptransport.IsOwnPAC(set["ProxyAutoConfigURLString"]):
		return BrowserPaperboat
	case set["ProxyAutoConfigEnable"] == "1" || set["HTTPEnable"] == "1" || set["HTTPSEnable"] == "1" || set["SOCKSEnable"] == "1":
		return BrowserOther
	}
	return BrowserUnset
}
