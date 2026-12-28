package lanscan

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

var ssdpGroup = netip.AddrPortFrom(netip.AddrFrom4([4]byte{239, 255, 255, 250}), 1900)

const (
	descriptionBytes   = 64 << 10
	descriptionTimeout = 1500 * time.Millisecond
	descriptionsAtOnce = 16
	maxDescriptions    = 256 // in one scan
	perDevice          = 3   // descriptions read from one address
)

// The search is sent twice, as UPnP asks: a lost datagram is not asked for again. MX is how many seconds devices may wait.
const ssdpSearch = "M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 1\r\nST: upnp:rootdevice\r\n\r\n"

// querySSDP asks the UPnP devices on this machine's own private networks who they are, within mdnsWait.
func querySSDP(ctx context.Context, own []netip.Prefix) map[netip.Addr]facts {
	ctx, cancel := context.WithTimeout(ctx, mdnsWait)
	defer cancel()
	deadline, _ := ctx.Deadline()
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	packets, done := make(chan mdnsPacket, 64), make(chan struct{})
	defer close(done)
	var conns []*net.UDPConn
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if addrs, err := iface.Addrs(); err != nil || !privateOnly(addrs) {
			continue // a server's public network: not asked, and some providers take a search there for an attack
		}
		conn, err := multicastSend(iface, ssdpGroup, 2, []byte(ssdpSearch))
		if err != nil {
			continue // mDNS, sent the same way, says why
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(deadline)
		conns = append(conns, conn)
		go readPackets(conn, 0, packets, done)
	}
	again := time.NewTimer(300 * time.Millisecond)
	defer again.Stop()
	reader := newDescriptions(ctx, own)
	for ended := 0; ended < len(conns); {
		select {
		case <-ctx.Done():
			return reader.found()
		case <-again.C:
			for _, conn := range conns {
				_, _ = conn.WriteToUDPAddrPort([]byte(ssdpSearch), ssdpGroup)
			}
		case packet := <-packets:
			if packet.payload == nil {
				ended++
				continue
			}
			reader.read(packet.source, packet.payload)
		}
	}
	return reader.found()
}

// privateOnly reports whether an interface's IPv4 addresses are all private ones, and there is one.
func privateOnly(addrs []net.Addr) bool {
	private := false
	for _, addr := range addrs {
		if network, ok := addr.(*net.IPNet); ok && network.IP.To4() != nil && !network.IP.IsLinkLocalUnicast() {
			if private = network.IP.IsPrivate(); !private {
				return false
			}
		}
	}
	return private
}

// descriptions reads what the devices that answered say about themselves.
type descriptions struct {
	ctx    context.Context
	own    []netip.Prefix
	client *http.Client
	slots  chan struct{}
	asked  map[string]bool
	per    map[netip.Addr]int
	wg     sync.WaitGroup
	mu     sync.Mutex
	facts  map[netip.Addr]facts
}

func newDescriptions(ctx context.Context, own []netip.Prefix) *descriptions {
	return &descriptions{ctx: ctx, own: own, slots: make(chan struct{}, descriptionsAtOnce), asked: map[string]bool{}, per: map[netip.Addr]int{}, facts: map[netip.Addr]facts{},
		client: &http.Client{Timeout: descriptionTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16 << 10}}}
}

func (d *descriptions) read(source netip.Addr, answer []byte) {
	location := ssdpLocation(answer, source)
	if location == "" || !nearby(source, d.own) || d.asked[location] || len(d.asked) >= maxDescriptions || d.per[source] >= perDevice {
		return
	}
	d.asked[location] = true
	d.per[source]++
	d.wg.Go(func() {
		defer safego.Report()
		select {
		case d.slots <- struct{}{}:
			defer func() { <-d.slots }()
		case <-d.ctx.Done():
			return
		}
		about, ok := d.fetch(location)
		if !ok {
			return
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		all := d.facts[source]
		for rank, name := range about.names {
			keep(&all.names, rank, name)
		}
		for rank, model := range about.models {
			keep(&all.models, rank, model)
		}
		if about.kind != "" && (all.kind == "" || about.kind < all.kind) {
			all.kind = about.kind
		}
		d.facts[source] = all
	})
}

func (d *descriptions) found() map[netip.Addr]facts {
	d.wg.Wait() // each ends with ctx
	return d.facts
}

func (d *descriptions) fetch(location string) (facts, bool) {
	request, err := http.NewRequestWithContext(d.ctx, http.MethodGet, location, nil)
	if err != nil {
		return facts{}, false
	}
	response, err := d.client.Do(request)
	if err != nil {
		return facts{}, false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return facts{}, false
	}
	return parseDescription(io.LimitReader(response.Body, descriptionBytes))
}

// ssdpLocation is where the device that answered from source describes itself, or "": plain http at that very address
// and nowhere else, whatever the answer says.
func ssdpLocation(answer []byte, source netip.Addr) string {
	whole := io.MultiReader(bytes.NewReader(answer[:min(len(answer), 4<<10)]), strings.NewReader("\r\n\r\n")) // some leave out the last line
	response, err := http.ReadResponse(bufio.NewReader(whole), nil)
	if err != nil {
		return ""
	}
	_ = response.Body.Close()
	text := response.Header.Get("Location")
	location, err := url.Parse(text)
	if err != nil || len(text) > 512 || response.StatusCode != http.StatusOK || location.Scheme != "http" || location.User != nil {
		return ""
	}
	host := location.Host
	if location.Port() == "" {
		host += ":80"
	}
	at, err := netip.ParseAddrPort(host)
	if err != nil || at.Port() == 0 || at.Addr() != source {
		return ""
	}
	location.Host = at.String()
	return location.String()
}

// parseDescription reads the root device of a UPnP description (UPnP Device Architecture 2.0, section 2.3). A document
// type, the only place entities come from, ends it.
func parseDescription(body io.Reader) (out facts, ok bool) {
	decoder := xml.NewDecoder(body)
	decoder.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil } // text that is not UTF-8 ends it
	var path []string
	fields := map[string]string{}
read:
	for {
		token, err := decoder.Token()
		if err != nil {
			break // the end, or a broken or cut document: what came before counts
		}
		switch token := token.(type) {
		case xml.Directive:
			return facts{}, false
		case xml.StartElement:
			if path = append(path, token.Name.Local); len(path) > 16 {
				return facts{}, false
			}
		case xml.EndElement:
			if path = path[:len(path)-1]; len(path) == 1 && token.Name.Local == "device" {
				break read
			}
		case xml.CharData:
			if len(path) == 3 && path[0] == "root" && path[1] == "device" && len(fields[path[2]]) < 1024 {
				fields[path[2]] += string(token)
			}
		}
	}
	kind := strings.ToLower(fields["deviceType"])
	if strings.Contains(kind, "wfadevice") { // the Wi-Fi setup button of a router, named after a sample program
		return facts{}, false
	}
	out.name(nameUPnP, fields["friendlyName"])
	out.model(nameUPnP, fields["modelName"])
	for part, is := range map[string]string{"internetgatewaydevice": wire.KindRouter, ":printer:": wire.KindPrinter, "zoneplayer": wire.KindSpeaker,
		":tvdevice:": wire.KindTV, "remotecontrolreceiver": wire.KindTV, ":dial:": wire.KindTV} {
		if strings.Contains(kind, part) {
			out.kind = is
		}
	}
	return out, len(out.names)+len(out.models) > 0 || out.kind != ""
}
