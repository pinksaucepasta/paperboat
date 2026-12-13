"""mitmproxy addon for the TLS-inspection rig: one line per CONNECT and per failure, and the PAC file on the PAC port.

Lines (tab-separated, UTC): `<time>\tCONNECT\t<host>:<port>`, `TLS-FAIL-CLIENT\t<sni>\t<error>` (the client refused
our certificate: pinning), `TLS-FAIL-SERVER\t<host>:<port>\t<error>` (we refused the upstream: self-signed),
`ERROR\t<host>:<port>\t<error>`, `PAC\t<client>`. The PAC file is http://127.0.0.1:<proxy port>/proxy.pac.
"""
import time

from mitmproxy import ctx, http


def _line(*fields):
    with open(ctx.options.pbrig_log, 'a', encoding='utf-8') as log:
        log.write('\t'.join([time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), *map(str, fields)]) + '\n')


def _address(conn):
    address = getattr(conn, 'address', None)
    return f'{address[0]}:{address[1]}' if address else '?'


class Rig:
    def load(self, loader):
        loader.add_option('pbrig_log', str, 'proxy.log', 'event log of the rig')
        loader.add_option('pbrig_proxy_port', int, 8899, 'the explicit proxy port the PAC names')

    def http_connect(self, flow):
        _line('CONNECT', f'{flow.request.host}:{flow.request.port}')

    def request(self, flow):
        request = flow.request  # a request for the proxy itself: the PAC file (mitmproxy refuses to forward it to itself)
        if request.host in ('127.0.0.1', 'localhost') and request.port == ctx.options.pbrig_proxy_port and \
                request.path == '/proxy.pac':
            _line('PAC', flow.client_conn.peername[0] if flow.client_conn.peername else '?')
            pac = ('function FindProxyForURL(url, host) {\n'
                   '  if (isPlainHostName(host) || host == "localhost" || shExpMatch(host, "127.*") || host == "::1")\n'
                   '    return "DIRECT";\n'
                   f'  return "PROXY 127.0.0.1:{ctx.options.pbrig_proxy_port}";\n}}\n')
            flow.response = http.Response.make(200, pac, {'Content-Type': 'application/x-ns-proxy-autoconfig'})

    def tls_failed_client(self, data):
        _line('TLS-FAIL-CLIENT', data.conn.sni or '?', data.conn.error)

    def tls_failed_server(self, data):
        _line('TLS-FAIL-SERVER', _address(data.conn), data.conn.error)

    def error(self, flow):
        _line('ERROR', _address(flow.server_conn), flow.error)


addons = [Rig()]
