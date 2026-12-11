# A company network with a TLS-inspecting firewall on this Windows host: the Windows twin of rig.sh (README.md).
# example.com and downloads.mitmproxy.org below are deliberate: the rig's verify target and its pinned official download.
#   rig.ps1 up [env|pac]   env: HTTPS_PROXY/HTTP_PROXY + WinHTTP + WinINET proxy; pac: WinINET AutoConfigURL
#   rig.ps1 verify | status | down | trust | untrust          (elevated; trust/untrust: the mitmproxy CA in/out of the OS store)
param([Parameter(Position = 0)][string]$Action, [Parameter(Position = 1)][string]$Mode = 'env')
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$Version = '12.2.1'
$Port = 8899
$D = 'C:\pbrig'
$Conf = "$D\conf"
$Log = "$D\proxy.log"
$Proxy = "http://127.0.0.1:$Port"
$Pac = "http://127.0.0.1:$Port/proxy.pac"
$Mitm = "$D\bin\mitmdump.exe"
$Vars = 'HTTPS_PROXY', 'HTTP_PROXY', 'NO_PROXY'
# WinINET of the signed-in user and of SYSTEM (Paperboat's service)
$Hives = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings',
         'Registry::HKEY_USERS\S-1-5-18\Software\Microsoft\Windows\CurrentVersion\Internet Settings'

function Say($text) { Write-Output "pbrig: $text" }
function Die($text) { throw "pbrig: $text" }

function Start-Mitm {
    New-Item -ItemType Directory -Force $D, $Conf | Out-Null
    Invoke-WebRequest -UseBasicParsing "https://downloads.mitmproxy.org/$Version/mitmproxy-$Version-windows-x86_64.zip" -OutFile "$D\m.zip"
    Expand-Archive -Force "$D\m.zip" "$D\bin"
    Remove-Item "$D\m.zip"
    if (-not (Test-Path $Mitm)) { Die "step install: no mitmdump.exe in the mitmproxy $Version archive" }
    Copy-Item (Join-Path $PSScriptRoot 'addon.py') "$D\addon.py"
    New-Item -ItemType File -Force $Log | Out-Null
    # started through WMI so it outlives this ssh session (whose job object ends its children)
    $line = "cmd.exe /c `"`"$Mitm`" --mode regular@$Port --set confdir=$Conf " +
            "--set ssl_insecure=false -s $D\addon.py --set pbrig_log=$Log --set pbrig_proxy_port=$Port > $D\mitmdump.out 2>&1`""
    Invoke-CimMethod -ClassName Win32_Process -MethodName Create -Arguments @{ CommandLine = $line; CurrentDirectory = $D } | Out-Null
    foreach ($i in 1..60) {
        curl.exe -fs -m 2 --noproxy '*' $Pac | Out-Null
        if ((Test-Path "$Conf\mitmproxy-ca-cert.cer") -and $LASTEXITCODE -eq 0) { return }
        Start-Sleep 1
    }
    Get-Content -Tail 20 "$D\mitmdump.out" -ErrorAction SilentlyContinue
    Die "step start: mitmdump did not serve $Pac within 60 s"
}

function Set-Proxy($mode) {
    $env = @()
    if ($mode -eq 'env') {
        foreach ($v in 'HTTPS_PROXY', 'HTTP_PROXY') { [Environment]::SetEnvironmentVariable($v, $Proxy, 'Machine'); $env += "`$env:$v = '$Proxy'" }
        [Environment]::SetEnvironmentVariable('NO_PROXY', 'localhost,127.0.0.1,::1', 'Machine')
        $env += "`$env:NO_PROXY = 'localhost,127.0.0.1,::1'"
        netsh winhttp set proxy proxy-server="127.0.0.1:$Port" bypass-list="<local>;localhost;127.0.0.1" | Out-Null
    }
    Set-Content "$D\env.ps1" ($env -join "`n")
    foreach ($h in $Hives) {
        if (-not (Test-Path $h)) { New-Item -Force $h | Out-Null }
        if ($mode -eq 'env') {
            Set-ItemProperty $h ProxyEnable 1 -Type DWord
            Set-ItemProperty $h ProxyServer "127.0.0.1:$Port"
            Set-ItemProperty $h ProxyOverride '<local>;localhost;127.0.0.1'
            Remove-ItemProperty $h AutoConfigURL -ErrorAction SilentlyContinue
        } else {
            # the PAC is the only system proxy: an enabled explicit proxy would shadow it
            Set-ItemProperty $h ProxyEnable 0 -Type DWord
            Remove-ItemProperty $h ProxyServer, ProxyOverride -ErrorAction SilentlyContinue
            Set-ItemProperty $h AutoConfigURL $Pac
        }
    }
}

function Clear-Proxy {
    foreach ($v in $Vars) { [Environment]::SetEnvironmentVariable($v, $null, 'Machine') }
    netsh winhttp reset proxy | Out-Null
    foreach ($h in $Hives) {
        if (-not (Test-Path $h)) { continue }
        Set-ItemProperty $h ProxyEnable 0 -Type DWord
        Remove-ItemProperty $h ProxyServer, ProxyOverride, AutoConfigURL -ErrorAction SilentlyContinue
    }
}

function Set-Firewall {
    Get-NetFirewallProfile | ForEach-Object { [pscustomobject]@{ Name = $_.Name; Enabled = "$($_.Enabled)"
            DefaultOutboundAction = "$($_.DefaultOutboundAction)"; LogAllowed = "$($_.LogAllowed)"; LogBlocked = "$($_.LogBlocked)" } } |
        ConvertTo-Json | Set-Content "$D\firewall.was.json"
    $rule = @{ Group = 'pbrig'; Direction = 'Outbound'; Action = 'Allow' }
    New-NetFirewallRule @rule -DisplayName 'pbrig: mitmdump' -Program $Mitm | Out-Null
    # The pool runner's agent and its reverse ssh tunnel must keep working, or the host is lost.
    $runner = Get-Process Runner.Listener, Runner.Worker -ErrorAction SilentlyContinue | ForEach-Object Path | Sort-Object -Unique
    foreach ($p in $runner) { New-NetFirewallRule @rule -DisplayName "pbrig: $(Split-Path -Leaf $p)" -Program $p | Out-Null }
    $tunnel = Get-NetTCPConnection -State Established -RemotePort 22 -ErrorAction SilentlyContinue |
        Where-Object { $_.RemoteAddress -notmatch '^(127\.|::1$)' } | ForEach-Object RemoteAddress | Sort-Object -Unique
    if ($tunnel) { New-NetFirewallRule @rule -DisplayName 'pbrig: ssh tunnel' -Protocol TCP -RemotePort 22 -RemoteAddress $tunnel | Out-Null }
    $dns = Get-DnsClientServerAddress | ForEach-Object ServerAddresses | Where-Object { $_ -notmatch '^(127\.|::1$|fec0:)' } | Sort-Object -Unique
    if ($dns) {
        foreach ($proto in 'UDP', 'TCP') { New-NetFirewallRule @rule -DisplayName "pbrig: DNS $proto" -Protocol $proto -RemotePort 53 -RemoteAddress $dns | Out-Null }
    }
    Set-NetFirewallProfile -All -Enabled True -DefaultOutboundAction Block -LogAllowed True -LogBlocked True
    Say "firewall: outbound blocked by default; allowed: mitmdump, $($runner -join ', '), tunnel $($tunnel -join ','), DNS $($dns -join ',')"
}

function Clear-Firewall {
    # the profiles first: removing an allow rule while outbound still blocks cuts the connections it allowed (the tunnel)
    if (Test-Path "$D\firewall.was.json") {
        foreach ($p in Get-Content "$D\firewall.was.json" | ConvertFrom-Json) {
            Set-NetFirewallProfile -Name $p.Name -Enabled $p.Enabled -DefaultOutboundAction $p.DefaultOutboundAction `
                -LogAllowed $p.LogAllowed -LogBlocked $p.LogBlocked
        }
    }
    Remove-NetFirewallRule -Group pbrig -ErrorAction SilentlyContinue
}

function Up($mode) {
    if ($mode -notin 'env', 'pac') { Die "mode is env or pac, not $mode" }
    if (Test-Path "$D\mode") { Die "already up ($(Get-Content "$D\mode")); run down first" }
    # the mode file first, as in rig.sh: a failed up is seen by status and removed by down, never silently retryable
    New-Item -ItemType Directory -Force $D | Out-Null
    Set-Content "$D\mode" $mode
    Start-Mitm
    $ca = Import-Certificate -FilePath "$Conf\mitmproxy-ca-cert.cer" -CertStoreLocation Cert:\LocalMachine\Root
    Set-Content "$D\ca.thumbprint" $ca.Thumbprint
    Set-Proxy $mode
    Set-Firewall
    Say "up: mode $mode, proxy $Proxy, PAC $Pac, log $Log; shell settings: . $D\env.ps1"
}

function Trust-Ca {
    $ca = Import-Certificate -FilePath "$Conf\mitmproxy-ca-cert.cer" -CertStoreLocation Cert:\LocalMachine\Root
    Set-Content "$D\ca.thumbprint" $ca.Thumbprint
    Say 'trust: the mitmproxy CA is in the LocalMachine\Root store'
}

function Untrust-Ca {
    if (Test-Path "$D\ca.thumbprint") { Remove-Item -ErrorAction SilentlyContinue "Cert:\LocalMachine\Root\$(Get-Content "$D\ca.thumbprint")" }
    Say 'untrust: the mitmproxy CA is out of the OS store (the proxy still intercepts TLS)'
}

function Down {
    # every step runs whatever the others did: a pool host is reused, and $ErrorActionPreference = 'Stop'
    # would leave the rest (firewall, CA, proxy) behind after the first failure
    $ErrorActionPreference = 'Continue'
    Clear-Firewall
    Get-Process mitmdump -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
    foreach ($i in 1..40) {
        if (-not (Get-Process mitmdump -ErrorAction SilentlyContinue)) { break }
        Start-Sleep -Milliseconds 250
    }
    if (Get-Process mitmdump -ErrorAction SilentlyContinue) { Die 'step down: mitmdump did not exit within 10 s of Stop-Process' }
    if (Test-Path "$D\ca.thumbprint") { Remove-Item -ErrorAction SilentlyContinue "Cert:\LocalMachine\Root\$(Get-Content "$D\ca.thumbprint")" }
    Clear-Proxy
    Start-Sleep 1
    Remove-Item -Recurse -Force $D -ErrorAction SilentlyContinue
    if (Test-Path $D) { Die "step down: $D still exists after removal; the rig is not down" }
    Say 'down: proxy stopped, firewall, CA and proxy settings restored, C:\pbrig removed'
}

function Test-Rig {
    $bad = 0
    curl.exe -s --noproxy '*' -m 10 -o NUL https://example.com
    if ($LASTEXITCODE -eq 0) { Say 'FAIL direct HTTPS to example.com left the box'; $bad = 1 } else { Say 'ok   direct HTTPS is blocked' }
    $udp = New-Object Net.Sockets.UdpClient
    $udp.Client.ReceiveTimeout = 3000
    $query = [byte[]] -split ('abcd01000001000000000000076578616d706c6503636f6d0000010001' -replace '..', '0x$& ')
    $answered = $false
    $system = Get-DnsClientServerAddress | ForEach-Object ServerAddresses  # DNS to these is allowed on purpose
    foreach ($server in @('1.1.1.1', '9.9.9.9') | Where-Object { $_ -notin $system }) {
        try { [void]$udp.Send($query, $query.Length, $server, 53); $from = $null; [void]$udp.Receive([ref]$from); $answered = $true } catch {}
    }
    if ($answered) { Say 'FAIL a UDP DNS query to a public resolver that is not the system''s was answered'; $bad = 1 } else { Say 'ok   UDP to the internet is blocked' }
    try {
        $request = [Net.HttpWebRequest]::Create('https://example.com')
        $request.Proxy = New-Object Net.WebProxy($Proxy)
        $request.GetResponse().Close()
        $issuer = $request.ServicePoint.Certificate.Issuer
        if ($issuer -match 'mitmproxy') { Say "ok   https://example.com via the proxy, OS-trusted mitmproxy CA ($issuer)" }
        else { Say "FAIL the proxy did not inspect TLS (issuer $issuer)"; $bad = 1 }
    } catch { Say "FAIL https://example.com via the proxy: $($_.Exception.Message)"; $bad = 1 }
    $code = '000'
    $refused = $false
    try {
        $rsa = [Security.Cryptography.RSA]::Create(2048)
        $req = [Security.Cryptography.X509Certificates.CertificateRequest]::new(
            'CN=127.0.0.1',
            $rsa,
            [Security.Cryptography.HashAlgorithmName]::SHA256,
            [Security.Cryptography.RSASignaturePadding]::Pkcs1)
        $san = [Security.Cryptography.X509Certificates.SubjectAlternativeNameBuilder]::new()
        $san.AddIpAddress([Net.IPAddress]::Loopback)
        $req.CertificateExtensions.Add($san.Build())
        $tmpCert = $req.CreateSelfSigned([DateTimeOffset]::UtcNow.AddDays(-1), [DateTimeOffset]::UtcNow.AddDays(1))
        $cert = [Security.Cryptography.X509Certificates.X509Certificate2]::new(
            $tmpCert.Export([Security.Cryptography.X509Certificates.X509ContentType]::Pfx),
            '',
            [Security.Cryptography.X509Certificates.X509KeyStorageFlags]::Exportable)
        $listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
        $listener.Start()
        $ssPort = $listener.LocalEndpoint.Port
        $ps = [PowerShell]::Create().AddScript({
            param($listener, $cert)
            while ($true) {
                try {
                    $c = $listener.AcceptTcpClient()
                    $s = [Net.Security.SslStream]::new($c.GetStream(), $false)
                    try { $s.AuthenticateAsServer($cert) } catch {} finally { $s.Dispose(); $c.Dispose() }
                } catch { break }
            }
        }).AddArgument($listener).AddArgument($cert)
        $null = $ps.BeginInvoke()
        $before = (Get-Content $Log -ErrorAction SilentlyContinue | Measure-Object -Line).Lines
        try {
            $code = curl.exe -s --ssl-no-revoke -m 15 -x $Proxy --noproxy pbrig-none -o NUL -w '%{http_code}' "https://127.0.0.1:$ssPort/"
        } finally {
            $listener.Stop()
            $ps.Stop()
            $ps.Dispose()
            $cert.Dispose()
            $rsa.Dispose()
        }
        $refused = (Get-Content $Log -ErrorAction SilentlyContinue | Select-Object -Skip $before) -match "TLS-FAIL-SERVER`t127\.0\.0\.1:$ssPort`t.*self-signed"
    } catch {
        Say "FAIL self-signed upstream check errored: $($_.Exception.Message)"
        $bad = 1
    }
    if ($code -ne '200' -and $code -ne '000' -and $refused) { Say "ok   a self-signed upstream is refused (HTTP $code)" }
    else { Say "FAIL self-signed upstream not refused ($code)"; $bad = 1 }
    if ((curl.exe -fs -m 5 --noproxy '*' $Pac) -match "PROXY 127.0.0.1:$Port") { Say "ok   $Pac is served" } else { Say "FAIL $Pac is not served"; $bad = 1 }
    exit $bad
}

function Show-Status {
    if (-not (Test-Path "$D\mode")) { Say 'down'; exit 1 }
    Say "mode $(Get-Content "$D\mode"); mitmdump: $((Get-Process mitmdump -ErrorAction SilentlyContinue).Id -join ' ')"
    $events = Get-Content $Log | ForEach-Object { , ($_ -split "`t") }
    '== CONNECTed hosts (count host:port)'
    $events | Where-Object { $_[1] -eq 'CONNECT' } | Group-Object { $_[2] } | Sort-Object Count -Descending | ForEach-Object { '{0,7} {1}' -f $_.Count, $_.Name }
    '== TLS failures and errors (count kind target)'
    $events | Where-Object { $_[1] -match '^(TLS-FAIL|ERROR)' } | Group-Object { "$($_[1]) $($_[2])" } | Sort-Object Count -Descending | ForEach-Object { '{0,7} {1}' -f $_.Count, $_.Name }
    '== firewall (default outbound action per profile; enabled outbound Allow rules for any program outside pbrig)'
    Get-NetFirewallProfile | ForEach-Object { "  $($_.Name): $($_.DefaultOutboundAction)" }
    Get-NetFirewallRule -Direction Outbound -Action Allow -Enabled True | Where-Object Group -ne 'pbrig' |
        Where-Object { -not $_.Owner -and ($_ | Get-NetFirewallApplicationFilter).Program -eq 'Any' -and
                       ($_ | Get-NetFirewallServiceFilter).Service -eq 'Any' } |
        ForEach-Object { "  allow-any: $($_.DisplayName)" }
    $fw = "$env:SystemRoot\System32\LogFiles\Firewall\pfirewall.log"
    $sent = Get-Content $fw -ErrorAction SilentlyContinue | Where-Object { $_ -match ' SEND' } | ForEach-Object { , ($_ -split ' ') }
    $outside = { $_[5] -notmatch '^(127\.|::1$|0\.0\.0\.0|255\.|224\.|ff0)' }
    '== UDP sent to non-loopback addresses (firewall log: action dst:port count); only DNS may be ALLOW'
    $sent | Where-Object { $_[3] -eq 'UDP' } | Where-Object $outside | Group-Object { "$($_[2]) $($_[5]):$($_[7])" } |
        Sort-Object Count -Descending | Select-Object -First 30 | ForEach-Object { '{0,7} {1}' -f $_.Count, $_.Name }
    '== TCP dropped (dst:port count)'
    $sent | Where-Object { $_[3] -eq 'TCP' -and $_[2] -eq 'DROP' } | Where-Object $outside | Group-Object { "$($_[5]):$($_[7])" } |
        Sort-Object Count -Descending | Select-Object -First 30 | ForEach-Object { '{0,7} {1}' -f $_.Count, $_.Name }
    '== proxy log tail'
    Get-Content -Tail 40 $Log
}

switch ($Action) {
    'up' { Up $Mode }
    'down' { Down }
    'verify' { Test-Rig }
    'status' { Show-Status }
    'trust' { Trust-Ca }
    'untrust' { Untrust-Ca }
    default { Get-Content $PSCommandPath -TotalCount 3; exit 2 }
}
