"""Drive a Windows device from the Linux controller: only pb.exe and small PowerShell snippets run there.

The device-smoke checks keep their logic on the controller. Set PB_SMOKE_WINDOWS_PB to the pb.exe path from the
saved `pb install --json` receipt (install_path.py prints it) and pb_path() returns a WindowsPb that
pairing_lifecycle.command_result runs over SSH, so no check needs python3 on the device. SMOKE_WINDOWS_PASSWORD (never
printed) and SMOKE_WINDOWS_SSH pick the login from the local target configuration.

Every device call sends a PowerShell script and its JSON payload on stdin behind a one-line -EncodedCommand
bootstrap (the command line stays far below cmd.exe's 8191 characters whatever the payload size). pb runs through
System.Diagnostics.Process with byte-exact stdin/stdout/stderr, an env overlay and a hard timeout that kills the
process tree, and comes back as one JSON envelope, so PowerShell's CLIXML/encoding quirks never touch pb output.
"""
import base64
import contextlib
import functools
import gzip
import hashlib
import json
import os
import pathlib
import pwd
import random
import re
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import uuid

from dev_targets import smoke_value
MISSING = 3  # exit code of a snippet whose file does not exist
REFUSED = 4  # exit code of EXCHANGE when nothing accepts the connection

# Runs after stdin has set $a to "<base64 script>", "<base64 JSON payload in lines>": the script runs with $req set.
BOOTSTRAP = ("$ErrorActionPreference='Stop';$ProgressPreference='SilentlyContinue';"
             "$s=[Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($a[0].Trim()));"
             "$req=[Text.Encoding]::UTF8.GetString([Convert]::FromBase64String((($a[1..($a.Length-1)]|ForEach-Object{$_.Trim()}) -join '')))|ConvertFrom-Json;"
             "try{Invoke-Expression $s}catch{[Console]::Error.WriteLine($_);exit 1};exit 0")

RUN = r"""
$ErrorActionPreference='Stop'
$i=New-Object Diagnostics.ProcessStartInfo
$i.FileName=$req.exe;$i.Arguments=$req.args;$i.UseShellExecute=$false
$i.RedirectStandardInput=$true;$i.RedirectStandardOutput=$true;$i.RedirectStandardError=$true
if($req.cwd){$i.WorkingDirectory=$req.cwd}
if($req.env){foreach($e in $req.env.PSObject.Properties){$i.EnvironmentVariables[$e.Name]=[string]$e.Value}}
$p=[Diagnostics.Process]::Start($i)
$om=New-Object IO.MemoryStream;$em=New-Object IO.MemoryStream
if($req.delay_ms -gt 0){Start-Sleep -Milliseconds $req.delay_ms}
$ot=$p.StandardOutput.BaseStream.CopyToAsync($om);$et=$p.StandardError.BaseStream.CopyToAsync($em)
try{$b=$(if($req.input_file){[IO.File]::ReadAllBytes($req.input_file)}else{[Convert]::FromBase64String($req.input)});$p.StandardInput.BaseStream.Write($b,0,$b.Length)}catch{}
try{$p.StandardInput.Close()}catch{}
$t=-not $p.WaitForExit([int]$req.timeout_ms)
if($t){& cmd.exe /c "taskkill /T /F /PID $($p.Id) >nul 2>&1";[void]$p.WaitForExit(10000)}
[void]$ot.Wait(5000);[void]$et.Wait(5000)
[Console]::Out.Write('{"rc":'+$(if($t){-1}else{$p.ExitCode})+',"timed_out":'+$(if($t){'true'}else{'false'})+',"out":"')
[Console]::Out.Write([Convert]::ToBase64String($om.ToArray()));[Console]::Out.Write('","err":"')
[Console]::Out.Write([Convert]::ToBase64String($em.ToArray()));[Console]::Out.Write('"}')
"""

READ = ("if(-not(Test-Path -LiteralPath $req.path -PathType Leaf)){exit 3}\n"
        # FileShare ReadWrite: a running process may still have the file open for writing (a job's output).
        "$f=New-Object IO.FileStream($req.path,[IO.FileMode]::Open,[IO.FileAccess]::Read,[IO.FileShare]::ReadWrite)\n"
        "$m=New-Object IO.MemoryStream;$f.CopyTo($m);$f.Close();[Convert]::ToBase64String($m.ToArray())")
WRITE = ("$d=Split-Path -Parent $req.path;if($d){[void](New-Item -ItemType Directory -Force -Path $d)}\n"
         "$f=New-Object IO.FileStream($req.path,$(if($req.append){[IO.FileMode]::Append}else{[IO.FileMode]::Create}))\n"
         "$b=[Convert]::FromBase64String($req.data);$f.Write($b,0,$b.Length);$f.Close()")
# Windows OpenSSH stalls when more than a few KB arrive on a session's stdin (a 40 KB write never answered on the Windows device),
# so anything larger travels in pieces of this many bytes.
CHUNK = 3000
EXISTS = "if(Test-Path -LiteralPath $req.path){'yes'}else{'no'}"
OWNER_ONLY = ('& icacls.exe $req.path /inheritance:r /grant:r "$([Security.Principal.WindowsIdentity]::GetCurrent().Name):(F)" | Out-Null\n'
              "if($LASTEXITCODE -ne 0){throw 'icacls failed'}")
# The enrollment token file ACL pb's pair requires (bootstrap token_file_windows.go): exactly SYSTEM and the current user,
# full control, nothing inherited, owned by the user (OWNER_ONLY's user alone is refused: 1 ACE instead of 2; a file
# created over ssh is owned by Administrators and carries their ACE).
TOKEN_FILE = ('$u=[Security.Principal.WindowsIdentity]::GetCurrent().Name\n'
              '& icacls.exe $req.path /setowner $u | Out-Null;if($LASTEXITCODE -ne 0){throw "icacls setowner failed"}\n'
              '& icacls.exe $req.path /inheritance:r /grant:r "${u}:(F)" "*S-1-5-18:(F)" | Out-Null;if($LASTEXITCODE -ne 0){throw "icacls grant failed"}\n'
              '& icacls.exe $req.path /remove "*S-1-5-32-544" | Out-Null\n'
              "if($LASTEXITCODE -ne 0){throw 'icacls remove failed'}")  # a file made over ssh is owned by Administrators
# pb's own private file ACL (configsync currentPrivateFileDescriptor): protected, full control for SYSTEM,
# Administrators and the user, in that order. pb compares the DACL text, so icacls (which orders entries itself) won't do.
PRIVATE = ("$u=[Security.Principal.WindowsIdentity]::GetCurrent().User.Value\n"
           "$d='D:P(A;;FA;;;SY)(A;;FA;;;BA)';if($u -ne 'S-1-5-18'){$d+=\"(A;;FA;;;$u)\"}\n"
           "$s=New-Object Security.AccessControl.FileSecurity\n"
           "$s.SetSecurityDescriptorSddlForm($d,[Security.AccessControl.AccessControlSections]::Access)\n"
           "Set-Acl -LiteralPath $req.path -AclObject $s")
# Stop, start or restart the one service whose name matches $req.pattern and wait until it is there (systemctl stop/start/restart).
SERVICE = ("$s=@(Get-Service -Name $req.pattern -ErrorAction SilentlyContinue)\n"
           "if($s.Count -ne 1){throw ('expected one service '+$req.pattern+', found '+$s.Count)}\n"
           "if($req.action -ne 'start'){Stop-Service -InputObject $s[0] -Force;$s[0].WaitForStatus('Stopped','00:01:00')}\n"
           "if($req.action -ne 'stop'){Start-Service -InputObject $s[0];$s[0].WaitForStatus('Running','00:01:00')}")
COPY = "Copy-Item -LiteralPath $req.source -Destination $req.target -Force"
UNLINK = "Remove-Item -LiteralPath $req.path -Recurse -Force -ErrorAction SilentlyContinue"
MKDIR = "[void](New-Item -ItemType Directory -Force -Path $req.path)"
SHA256 = ("if(-not(Test-Path -LiteralPath $req.path -PathType Leaf)){exit 3}\n"
          "(Get-FileHash -LiteralPath $req.path -Algorithm SHA256).Hash.ToLower()")
SIZE = "if(-not(Test-Path -LiteralPath $req.path -PathType Leaf)){exit 3}\n(Get-Item -LiteralPath $req.path).Length"
ENV = ("if($req.name -eq 'STATE'){if($env:XDG_STATE_HOME){$env:XDG_STATE_HOME}"
       "else{[Environment]::GetFolderPath('LocalApplicationData')}}"
       "else{[Environment]::GetEnvironmentVariable($req.name)}")
SERVICES = ("@(Get-Service -Name $req.pattern -ErrorAction SilentlyContinue|"
            "Select-Object Name,@{n='Status';e={[string]$_.Status}},@{n='StartType';e={[string]$_.StartType}})|"
            "ConvertTo-Json -Compress")
# The child never inherits the SSH session's pipes (Windows OpenSSH keeps a session open while a child holds them):
# all three standard handles go to files in $req.dir. $IsWindows is undefined (so true) in Windows PowerShell 5.1;
# -WindowStyle does not exist on pwsh for Linux.
START = ("[void](New-Item -ItemType Directory -Force -Path $req.dir)\n"
         "$z=Join-Path $req.dir 'start.in';[IO.File]::WriteAllBytes($z,[byte[]]@())\n"
         # Windows OpenSSH ends every process of the session when it closes (job object), so a process that must
         # outlive this snippet is created by WMI, outside the session. It has no console window and no handles of ours.
         "if($IsWindows -ne $false){$r=Invoke-CimMethod -ClassName Win32_Process -MethodName Create "
         "-Arguments @{CommandLine=$req.cmdline}\n"
         "if($r.ReturnValue -ne 0){throw ('process create failed: '+$r.ReturnValue)};$r.ProcessId;exit 0}\n"
         # pwsh on Linux (unit tests): a plain detached child with its handles in files.
         "$o=@{FilePath=$req.exe;PassThru=$true;RedirectStandardInput=$z;"
         "RedirectStandardOutput=(Join-Path $req.dir 'start.out');RedirectStandardError=(Join-Path $req.dir 'start.err')}\n"
         "if($req.args){$o.ArgumentList=$req.args}\n"
         "(Start-Process @o).Id")
STOP = ("& cmd.exe /c \"taskkill /T /F /PID $($req.pid) >nul 2>&1\"\n"
        "for($i=0;$i -lt 50 -and (Get-Process -Id $req.pid -ErrorAction SilentlyContinue);$i++){Start-Sleep -Milliseconds 100}\n"
        "if(Get-Process -Id $req.pid -ErrorAction SilentlyContinue){exit 1}")
PROCESSES = ("@(Get-CimInstance Win32_Process|Where-Object{$_.CommandLine -match $req.pattern}|"
             "Select-Object ProcessId,Name)|ConvertTo-Json -Compress")
TASKS = ("@(Get-ScheduledTask -TaskPath $req.path -ErrorAction SilentlyContinue|"
         "Select-Object TaskName,@{n='State';e={[string]$_.State}})|ConvertTo-Json -Compress")
SERVICE_PATHS = ("@(Get-CimInstance Win32_Service|Where-Object{$_.Name -like $req.pattern}|"
                 "Select-Object Name,PathName)|ConvertTo-Json -Compress")
# Outgoing UDP except the $req.ports gaps (DNS by default) is dropped while the rule exists (the iptables/pf rule of the Unix checks): pb falls back
# to relays. TCP, and with it the controller's SSH, is untouched. A rule on a disabled firewall would do nothing.
UDP_BLOCK = ("if($req.action -eq 'remove'){Remove-NetFirewallRule -DisplayName $req.name -ErrorAction SilentlyContinue;exit 0}\n"
             "if(@(Get-NetFirewallProfile|Where-Object{-not $_.Enabled}).Count){throw 'Windows Firewall is off for a profile: a block rule would not be enforced'}\n"
             "[void](New-NetFirewallRule -DisplayName $req.name -Direction Outbound -Action Block -Protocol UDP -RemotePort @($req.ports))\n"
             # A socket that already sent keeps sending through a new Block rule (see NET_CUT): replace the pb.exe that own UDP sockets.
             "$k=@{};Get-NetUDPEndpoint|ForEach-Object{$k[[int]$_.OwningProcess]=1}\n"
             "$pp=@(Get-ChildItem -LiteralPath (Join-Path $env:ProgramFiles 'Paperboat') -Recurse -Filter pb.exe -File|ForEach-Object{$_.FullName})\n"
             "Get-Process pb -ErrorAction SilentlyContinue|Where-Object{$k.ContainsKey([int]$_.Id) -and $pp -contains $_.Path}|Stop-Process -Force")
# Blocks pb.exe's own traffic (every pb.exe under Program Files\\Paperboat: the daemon, the host runtime, the client) to
# $req.addr and, with $req.inbound, from them; the program scope keeps the controller's SSH (sshd, the runner's tunnel
# ssh.exe) alive, which a machine-wide cut would sever. The firewall drops silently: no reset, no link-down.
NET_CUT = ("if($req.action -eq 'remove'){Remove-NetFirewallRule -DisplayName $req.name -ErrorAction SilentlyContinue;exit 0}\n"
           "if(@(Get-NetFirewallProfile|Where-Object{-not $_.Enabled}).Count){throw 'Windows Firewall is off for a profile: a block rule would not be enforced'}\n"
           # Rules a killed or failed earlier cut left behind (6 on 2026-11-19) go first: a cut is made by one session at a time.
           "Get-NetFirewallRule -DisplayName 'PaperboatSmoke-cut-*' -ErrorAction SilentlyContinue|Remove-NetFirewallRule\n"
           "$p=@(Get-ChildItem -LiteralPath (Join-Path $env:ProgramFiles 'Paperboat') -Recurse -Filter pb.exe -File|ForEach-Object{$_.FullName})\n"
           "if(-not $p.Count){throw 'no pb.exe under Program Files\\Paperboat'}\n"
           "foreach($d in @('Outbound')+$(if($req.inbound){@('Inbound')}else{@()})){foreach($x in $p){foreach($pr in $(if($req.ports){@($req.protos)}else{@('')})){\n"
           "$a=@{DisplayName=$req.name;Direction=$d;Action='Block';Program=$x;RemoteAddress=@($req.addr)}\n"
           "if($req.ports){$a.Protocol=$pr;$a.RemotePort=@($req.ports)}\n"
           "[void](New-NetFirewallRule @a)}}}\n"
           # $req.keep: the caller needs the sessions of the running pb.exe to live (the control outage drill). A TCP flow needs no
           # restart: Windows ends the established connections the rule blocks (see CLIENT_CUT), and the caller proves the cut took.
           "if($req.keep){exit 0}\n"
           # Windows Firewall judges a flow once, when its socket first uses it: a pb.exe that already talks to the addresses keeps
           # sending and receiving through a new Block rule (2026-11-17: 193 of 442 packets per 30 s still left the machine). Stopping
           # the pb.exe that own such sockets (their services restart them) makes every flow new, so the rule decides it.
           "$k=@{}\n"
           "if(-not $req.ports -or $req.protos -contains 'UDP'){Get-NetUDPEndpoint|ForEach-Object{$k[[int]$_.OwningProcess]=1}}\n"
           "if(-not $req.ports -or $req.protos -contains 'TCP'){Get-NetTCPConnection -State Established -ErrorAction SilentlyContinue|"
           "Where-Object{$_.RemoteAddress -notin '127.0.0.1','::1' -and (-not $req.ports -or $req.ports -contains $_.RemotePort)}|"
           "ForEach-Object{$k[[int]$_.OwningProcess]=1}}\n"
           "Get-Process pb -ErrorAction SilentlyContinue|Where-Object{$k.ContainsKey([int]$_.Id) -and $p -contains $_.Path}|Stop-Process -Force")
# The direct-path cut (direct_path_cut.py): drops UDP between this device and the peer's $req.addr, both directions, for every program, and
# restarts nothing. NET_CUT's rules were scoped to the pb.exe files under Program Files\\Paperboat and judged by the firewall once per flow,
# so a pb.exe that already talked to the peer kept its direct path and the check never saw it drop (2026-11-19). Here the rule does not
# name a program (any pb.exe, wherever it runs from, is cut), covers UDP only (the controller's SSH is TCP) and the IPv4 addresses are also
# routed to the loopback interface, which drops the packets of a flow the firewall already admitted.
PEER_UDP_CUT = ("if($req.action -eq 'remove'){Get-NetFirewallRule -DisplayName $req.name -ErrorAction SilentlyContinue|Remove-NetFirewallRule -ErrorAction SilentlyContinue\n"
                "foreach($a in @($req.addr)){if($a -notmatch ':'){& route.exe delete $a mask 255.255.255.255 0.0.0.0 if 1 *>$null}};exit 0}\n"
                "if(@(Get-NetFirewallProfile|Where-Object{-not $_.Enabled}).Count){throw 'Windows Firewall is off for a profile: a block rule would not be enforced'}\n"
                "Get-NetFirewallRule -DisplayName 'PaperboatSmoke-cut-*' -ErrorAction SilentlyContinue|Remove-NetFirewallRule\n"
                "foreach($d in 'Outbound','Inbound'){[void](New-NetFirewallRule -DisplayName $req.name -Direction $d -Action Block -Protocol UDP -RemoteAddress @($req.addr))}\n"
                "foreach($a in @($req.addr)){if($a -notmatch ':'){& route.exe add $a mask 255.255.255.255 0.0.0.0 if 1 metric 1 *>$null;if($LASTEXITCODE){throw \"route to $a failed\"}}}")
# The client cut (net_blip.py): this device loses pb's network while everything else on it (the controller's SSH and its tunnel,
# which share an address with a relay, so no route can tell them apart, and a hosted runner's job) keeps running. No
# process is restarted. Two layers, found by experiment on Server 2025 (2026-11-28):
#   - block rules for every pb.exe under Program Files\\Paperboat: Windows ends its established TCP connections and refuses every
#     new flow, but UDP flows that already exist keep leaving the network card (about 560 packets in 40 s);
#   - an IPsec block, which is judged per packet, on exactly the UDP ports pb owns when the cut starts (IPv4 only: a UDP flow
#     over IPv6 would show up as sent= in the proof and fail the row).
# The proof: pktmon records the network card for the cut (sent= packets that left from a port pb owned, captured= all that
# left) and Windows logs every packet its filters drop (dropped= the outgoing ones of a pb.exe).
CLIENT_CUT_NAME = 'PaperboatSmoke-client'
_DROP_AUDIT = '{0CCE9225-69AE-11D9-BED3-505054503030}'  # "Filtering Platform Packet Drop": events 5152
_CAPTURE = "(Join-Path $env:SystemRoot 'Temp\\PaperboatSmoke-client.etl')"
_PB_PORTS = ("$ids=@(Get-CimInstance Win32_Process -Filter \"Name='pb.exe'\"|ForEach-Object{[int]$_.ProcessId})\n"
             "$udp=@(Get-NetUDPEndpoint|Where-Object{$ids -contains [int]$_.OwningProcess -and $_.LocalAddress -notin '127.0.0.1','::1'}|"
             "ForEach-Object{[int]$_.LocalPort}|Sort-Object -Unique)\n"
             "$tcp=@(Get-NetTCPConnection -ErrorAction SilentlyContinue|Where-Object{$ids -contains [int]$_.OwningProcess -and "
             "$_.State -ne 'Listen' -and $_.RemoteAddress -notin '127.0.0.1','::1','0.0.0.0','::'}|"
             "ForEach-Object{'{0} {1} {2}' -f $_.LocalPort,($_.RemoteAddress -replace '%.*'),$_.RemotePort}|Sort-Object -Unique)\n")
# Lifts everything and removes its own task, only once nothing is left: the failsafe task runs it every minute from its deadline
# until then. $agent: PolicyAgent was stopped before the cut; $audit: packet drops were not audited before it.
CLIENT_CUT_LIFT = (
    "$ErrorActionPreference='Continue';$n='" + CLIENT_CUT_NAME + "'\n"
    "foreach($v in 'policy','filteraction','filterlist'){& netsh.exe ipsec static delete $v \"name=$n\"|Out-Null}\n"
    "Get-NetFirewallRule -DisplayName $n -ErrorAction SilentlyContinue|Remove-NetFirewallRule -ErrorAction SilentlyContinue\n"
    "$policy=(& netsh.exe ipsec static show policy \"name=$n\"|Out-String)\n"
    "if(@(Get-NetFirewallRule -DisplayName $n -ErrorAction SilentlyContinue).Count -or $policy -notmatch 'ERR IPsec'){throw \"the client cut is not lifted: $policy\"}\n"
    "if($agent){Stop-Service PolicyAgent -Force -ErrorAction SilentlyContinue}\n"
    "& cmd.exe /c 'pktmon stop >nul 2>&1'\n"
    "if($audit){& auditpol.exe /set /subcategory:'" + _DROP_AUDIT + "' /failure:disable|Out-Null}\n"
    "Unregister-ScheduledTask -TaskName $n -Confirm:$false -ErrorAction SilentlyContinue\n")
# The lift an earlier or the current cut registered (it knows what to restore), else one that restores no service or audit setting.
_RUN_LIFT = (
    "$t=Get-ScheduledTask -TaskName $req.name -ErrorAction SilentlyContinue\n"
    "$armed=[bool]$t\n"
    "if($t){$script=[Text.Encoding]::Unicode.GetString([Convert]::FromBase64String((@($t.Actions)[0].Arguments -split ' ')[-1]))}"
    "else{$script='$agent=$false;$audit=$false;'+\"`n\"+$req.lift}\n"
    "& ([ScriptBlock]::Create($script))\n")
CLIENT_CUT_ADD = (
    "$ErrorActionPreference='Stop';$n=$req.name\n"
    "if(@(Get-NetFirewallProfile|Where-Object{-not $_.Enabled}).Count){throw 'Windows Firewall is off for a profile: a block rule would not be enforced'}\n"
    "if(Get-ScheduledTask -TaskName $n -ErrorAction SilentlyContinue){\n" + _RUN_LIFT + "$ErrorActionPreference='Stop'}\n"
    "$audit=-not ((& auditpol.exe /get /subcategory:'" + _DROP_AUDIT + "' /r|Where-Object{$_}|ConvertFrom-Csv).'Inclusion Setting' -match 'Failure')\n"
    "$agent=(Get-Service PolicyAgent).Status -ne 'Running'\n"
    # the failsafe comes first: a SYSTEM task, so nothing that happens to this session or the controller can stop it
    "$encoded=[Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes(\"`$agent=`$$agent;`$audit=`$$audit`n\"+$req.lift))\n"
    "$action=New-ScheduledTaskAction -Execute 'powershell.exe' -Argument \"-NoProfile -NonInteractive -EncodedCommand $encoded\"\n"
    "$when=New-ScheduledTaskTrigger -Once -At (Get-Date).AddSeconds([int]$req.seconds) -RepetitionInterval (New-TimeSpan -Minutes 1)\n"
    "$settings=New-ScheduledTaskSettingsSet -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries\n"
    "[void](Register-ScheduledTask -TaskName $n -Force -User 'SYSTEM' -RunLevel Highest -Action $action -Trigger $when -Settings $settings)\n"
    "$pb=@(Get-ChildItem -LiteralPath (Join-Path $env:ProgramFiles 'Paperboat') -Recurse -Filter pb.exe -File|ForEach-Object{$_.FullName})\n"
    "if(-not $pb.Count){throw 'no pb.exe under Program Files\\Paperboat'}\n"
    "foreach($d in 'Outbound','Inbound'){foreach($x in $pb){[void](New-NetFirewallRule -DisplayName $n -Direction $d -Action Block -Program $x)}}\n"
    + _PB_PORTS +
    "if(-not $udp.Count){throw 'pb owns no UDP socket: is it running?'}\n"
    "function ipsec{$o=& netsh.exe ipsec static @args;if($LASTEXITCODE){throw \"netsh ipsec static ${args}: $o\"}}\n"
    "Start-Service PolicyAgent\n"
    "ipsec add policy \"name=$n\" assign=no\n"
    "ipsec add filterlist \"name=$n\"\n"
    "ipsec add filteraction \"name=$n\" action=block\n"
    "foreach($p in $udp){ipsec add filter \"filterlist=$n\" srcaddr=me dstaddr=any protocol=udp \"srcport=$p\" dstport=0 mirrored=yes}\n"
    "ipsec add rule \"name=$n\" \"policy=$n\" \"filterlist=$n\" \"filteraction=$n\"\n"
    "ipsec set policy \"name=$n\" assign=y\n"
    "& auditpol.exe /set /subcategory:'" + _DROP_AUDIT + "' /failure:enable|Out-Null\n"
    "if($LASTEXITCODE){throw 'auditpol could not enable the packet drop events'}\n"
    "Start-Sleep 2\n"  # packets already below the filters leave before the capture starts
    "& cmd.exe /c 'pktmon filter remove >nul 2>&1'\n"
    "$o=& pktmon.exe start --capture --comp nics --pkt-size 96 --file-size 256 -f " + _CAPTURE + "\n"
    "if($LASTEXITCODE){throw \"pktmon start: $o\"}\n"
    "@{since=[DateTime]::UtcNow.ToString('o');udp=$udp;tcp=$tcp}|ConvertTo-Json -Compress")
# Ends the capture while the cut still holds, then lifts. armed=false: the failsafe had lifted it already.
CLIENT_CUT_STOP = (
    "$ErrorActionPreference='Continue'\n" + _PB_PORTS +
    "$until=[DateTime]::UtcNow.ToString('o')\n"
    "& cmd.exe /c 'pktmon stop >nul 2>&1'\n"
    + _RUN_LIFT +
    "@{until=$until;armed=$armed;udp=$udp;tcp=$tcp}|ConvertTo-Json -Compress")
CLIENT_CUT_PROOF = (
    "$ErrorActionPreference='Stop';$etl=" + _CAPTURE + ";$txt=$etl+'.txt'\n"
    "& pktmon.exe etl2txt $etl --out $txt|Out-Null\n"
    "if($LASTEXITCODE){throw 'pktmon could not read the capture'}\n"
    "$local=@{};Get-NetIPAddress|ForEach-Object{$local[($_.IPAddress -replace '%.*')]=1}\n"
    "$ports=@{};foreach($p in @($req.udp)){$ports[\"udp $p\"]=1};foreach($c in @($req.tcp)){$ports[\"tcp $c\"]=1}\n"
    "$captured=0;$sent=0;$leaks=@{}\n"
    "foreach($line in [IO.File]::ReadLines($txt)){\n"
    " if($line -notmatch ', length \\d+: (\\S+)\\.(\\d+) > (\\S+)\\.(\\d+): (.*)$' -or -not $local[$matches[1]]){continue}\n"
    " $captured++\n"
    " $key=if($matches[5] -like 'Flags*'){'tcp {0} {1} {2}' -f $matches[2],$matches[3],$matches[4]}else{'udp {0}' -f $matches[2]}\n"
    " if($ports[$key]){$sent++;$leaks[\"$key > $($matches[3]):$($matches[4])\"]++}}\n"
    "Remove-Item -LiteralPath $etl,$txt -Force -ErrorAction SilentlyContinue\n"
    "$events=@{LogName='Security';Id=5152;StartTime=([datetime]$req.since);EndTime=([datetime]$req.until)}\n"
    "$dropped=@(Get-WinEvent -FilterHashtable $events -ErrorAction SilentlyContinue|Where-Object{[string]$_.Properties[1].Value -like '*\\pb.exe' -and "
    "$_.Properties[2].Value -eq '%%14593'}).Count\n"  # 14593 is Outbound: a dropped incoming packet does not show pb was sending
    "@{sent=$sent;captured=$captured;dropped=$dropped;leaks=@($leaks.Keys|Select-Object -First 5)}|ConvertTo-Json -Compress")
# SMOKE_PEER_CUT: a command that cuts the PEER instead of the Windows device (`<cmd> add all`, `<cmd> add server IP...`,
# `<cmd> add addresses IP...`, `<cmd> remove`; container_cut.sh HOST CONTAINER). NET_CUT has to stop pb.exe for its rule
# to apply, which turns "survives a network cut" into "survives a restart"; a peer-side cut leaves pb.exe running.
# `remove` prints the capture that proves the cut.
PEER_CUT = shlex.split(os.environ.get('SMOKE_PEER_CUT', ''))


def peer_cut(*args):
    done = subprocess.run(PEER_CUT + list(args), check=True, capture_output=True, text=True, timeout=120)
    sys.stderr.write(done.stderr)
    out = done.stdout.strip()
    if out:
        print(out, file=sys.stderr, flush=True)
    return proven_cut(out) if args[0] == 'remove' else out


def proven_cut(out):
    """The capture line a removed cut printed, once it shows the cut held."""
    # sent=0 alone also holds for an idle machine or a capture that never ran: the rules must have dropped something
    if not (re.search(r'\bsent=0\b', out) and re.search(r'\bdropped=[1-9]', out)):
        raise RuntimeError('not cut: the cut did not block traffic: ' + (out or 'no capture line'))
    return out


@contextlib.contextmanager
def peer_cut_held(*args):
    """The peer cut for the duration; yields a list that holds the capture line once the cut is removed."""
    capture = []
    peer_cut('add', *args)
    try:
        yield capture
    finally:
        capture.append(peer_cut('remove'))


@contextlib.contextmanager
def linux_silent_cut(out_match, in_match):
    """Drop this Linux machine's packets the way a dead network does: no send fails. An iptables DROP in OUTPUT fails
    sendmsg with EPERM and magicsock rebinds at once (magicsock_notplan9.go), so a check would measure that fast path
    instead of the ~6.5 s a real black hole takes. Outgoing packets matching out_match are marked and lost in a netem
    qdisc on the default-route interfaces (the send succeeds, nothing reaches the wire); incoming ones matching in_match
    are dropped in INPUT. Yields a list that holds the proof line once the cut is lifted."""
    sudo = lambda *a: subprocess.run(['sudo', '-n', *a], capture_output=True, text=True, timeout=30)
    routes = sudo('ip', 'route', 'show', 'default').stdout + sudo('ip', '-6', 'route', 'show', 'default').stdout
    devs = sorted(set(re.findall(r'\bdev (\S+)', routes)))
    if not devs:
        raise RuntimeError('silent cut: no default route on this machine')
    tag = ['-m', 'comment', '--comment', 'pbsilent']
    rules = [(t, ['-t', 'mangle'], 'OUTPUT', out_match + tag + ['-j', 'MARK', '--set-mark', '0x70b']) for t in ('iptables', 'ip6tables')]
    rules += [(t, [], 'INPUT', in_match + tag + ['-j', 'DROP']) for t in ('iptables', 'ip6tables')]
    proof, owned = [], []
    try:
        for dev in devs:
            if sudo('tc', 'qdisc', 'show', 'dev', dev, 'handle', '70b:').stdout.strip():
                continue  # a cut around this one (relay_home_wire: UDP cut, then a relay cut) already owns the qdisc, mark and filter
            owned.append(dev)
            for step in (['qdisc', 'add', 'dev', dev, 'root', 'handle', '70b:', 'prio', 'bands', '3', 'priomap'] + ['0'] * 16,
                         ['qdisc', 'add', 'dev', dev, 'parent', '70b:3', 'handle', '70c:', 'netem', 'loss', '100%'],
                         ['filter', 'add', 'dev', dev, 'parent', '70b:', 'protocol', 'all', 'prio', '1', 'handle', '0x70b',
                          'fw', 'flowid', '70b:3']):
                done = sudo('tc', *step)
                if done.returncode:
                    raise RuntimeError('silent cut: tc %s: %s' % (' '.join(step[:2]), done.stderr.strip()))
        added = {chain for tool, table, chain, rule in rules if not sudo(tool, *table, '-I', chain, *rule).returncode}
        if added != {'OUTPUT', 'INPUT'}:  # an address rule goes in for its own family only
            raise RuntimeError('silent cut: iptables could not add the rules (added: %s)' % ', '.join(sorted(added)))
        yield proof
    finally:
        lost = sum(int(n) for dev in devs for n in re.findall(r'dropped (\d+)', sudo('tc', '-s', 'qdisc', 'show', 'dev', dev,
                                                                                       'handle', '70c:').stdout))
        dropped = sum(int(line.split()[0]) for t in ('iptables', 'ip6tables')
                      for line in sudo(t, '-vnxL', 'INPUT').stdout.splitlines() if 'pbsilent' in line)
        for tool, table, chain, rule in rules:
            sudo(tool, *table, '-D', chain, *rule)
        for dev in owned:
            sudo('tc', 'qdisc', 'del', 'dev', dev, 'root', 'handle', '70b:')
        proof.append('silent cut on %s: %d outgoing packets lost after their send succeeded, %d incoming dropped'
                     % (','.join(devs), lost, dropped))
        print(proof[0], file=sys.stderr, flush=True)


LISTENING = ("try{$c=New-Object Net.Sockets.TcpClient('127.0.0.1',[int]$req.port);$c.Close();'yes'}catch{'no'}")
ALIVE = "if(Get-Process -Id $req.pid -ErrorAction SilentlyContinue){'yes'}else{'no'}"
WHICH = "(Get-Command $req.name -CommandType Application -ErrorAction SilentlyContinue|Select-Object -First 1).Source"
# Connects, sends $req.block $req.repeat times, half-closes, and returns up to 4 KiB of the reply as base64.
EXCHANGE = ("$c=New-Object Net.Sockets.TcpClient\ntry{$c.Connect($req.address,[int]$req.port)}catch{exit 4}\n"
            "$c.SendTimeout=20000;$c.ReceiveTimeout=20000;$s=$c.GetStream();$b=[Convert]::FromBase64String($req.block)\n"
            "for($i=0;$i -lt $req.repeat;$i++){$s.Write($b,0,$b.Length)}\n"
            "$c.Client.Shutdown([Net.Sockets.SocketShutdown]::Send)\n"
            "$m=New-Object IO.MemoryStream;$r=New-Object byte[] 4096\n"
            "while($m.Length -le 4096){$n=$s.Read($r,0,4096);if($n -le 0){break};$m.Write($r,0,$n)}\n"
            "$c.Close();[Convert]::ToBase64String($m.ToArray())")
# Connects, sends $req.block once and returns the first $req.block.Length bytes of the reply as base64, WITHOUT
# half-closing: a full-duplex echo through a proxy that ends the whole connection on a client FIN.
ECHO = ("$c=New-Object Net.Sockets.TcpClient\ntry{$c.Connect($req.address,[int]$req.port)}catch{exit 4}\n"
        "$c.SendTimeout=20000;$c.ReceiveTimeout=20000;$s=$c.GetStream();$b=[Convert]::FromBase64String($req.block)\n"
        "$s.Write($b,0,$b.Length);$m=New-Object IO.MemoryStream;$r=New-Object byte[] 4096\n"
        "while($m.Length -lt $b.Length){$n=$s.Read($r,0,4096);if($n -le 0){break};$m.Write($r,0,$n)}\n"
        "$c.Close();[Convert]::ToBase64String($m.ToArray())")
# How often $req.text occurs in the files of $req.dir matching $req.filter; a file the daemon is writing is shared.
COUNT = ("$n=0;Get-ChildItem -LiteralPath $req.dir -Filter $req.filter -File -Recurse:([bool]$req.recurse) -ErrorAction SilentlyContinue|ForEach-Object{"
         "$f=[IO.File]::Open($_.FullName,'Open','Read','ReadWrite');$t=(New-Object IO.StreamReader($f)).ReadToEnd();$f.Close();"
         "$n+=[regex]::Matches($t,[regex]::Escape($req.text)).Count};$n")
FILES = ("@(Get-ChildItem -LiteralPath $req.dir -Filter $req.filter -File -ErrorAction SilentlyContinue|"
         "ForEach-Object{$_.Name})|ConvertTo-Json -Compress")
# What PowerShell's tab completion offers for $req.line once the completion script in $req.path is loaded, with the
# directory of $req.exe first on PATH (the script calls `pb __complete`). The script is loaded from its text: the
# execution policy of the device may refuse a .ps1 file.
COMPLETE = ("$env:PATH=(Split-Path -Parent $req.exe)+[IO.Path]::PathSeparator+$env:PATH\n"
            ". ([scriptblock]::Create([IO.File]::ReadAllText($req.path)))\n"
            "$ErrorActionPreference='Continue'  # cobra's __complete always prints a directive line to stderr, which Stop would raise\n"
            "$r=TabExpansion2 $req.line $req.line.Length\n"
            "[Console]::Out.Write((@($r.CompletionMatches|ForEach-Object{$_.CompletionText.Trim()}) -join ','))")
# The lines of the files of $req.dir matching $req.filter that match the regex $req.pattern, base64 of UTF-8.
MATCHING_LINES = ("$o=New-Object Collections.Generic.List[string]\n"
                  "Get-ChildItem -LiteralPath $req.dir -Filter $req.filter -File -ErrorAction SilentlyContinue|ForEach-Object{\n"
                  "$f=[IO.File]::Open($_.FullName,'Open','Read','ReadWrite');$r=New-Object IO.StreamReader($f)\n"
                  "while($null -ne ($l=$r.ReadLine())){if($l -match $req.pattern){$o.Add($l)}};$f.Close()}\n"
                  "[Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes(($o -join \"`n\")))")
# Every file under $req.path as [{p: relative path with /, h: sha256}], base64 of UTF-8 JSON: Windows PowerShell
# writes stdout in the OEM code page, which would change a Unicode file name.
TREE = ("$r=(Get-Item -LiteralPath $req.path).FullName;$s=[Security.Cryptography.SHA256]::Create()\n"
        "$l=@(Get-ChildItem -LiteralPath $r -Recurse -File|ForEach-Object{@{p=$_.FullName.Substring($r.Length+1).Replace('\\','/');"
        "h=-join($s.ComputeHash([IO.File]::ReadAllBytes($_.FullName))|ForEach-Object{$_.ToString('x2')})}})\n"
        "[Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes((ConvertTo-Json -Compress -InputObject $l)))")

# Runs inside the detached wrapper: pb with output in files and the exit code in `rc` (Start-Process writes raw bytes).
SPAWN = ("$o=@{FilePath=$req.exe;RedirectStandardInput=$req.inp;RedirectStandardOutput=$req.out;"
         "RedirectStandardError=$req.err;PassThru=$true}\n"
         "if($IsWindows -ne $false){$o.WindowStyle='Hidden'}\n"
         "if($req.args){$o.ArgumentList=$req.args}\n"
         "$p=Start-Process @o\n"
         "$null=$p.Handle\n"  # without the handle, ExitCode is empty after WaitForExit
         "Set-Content -LiteralPath $req.child -Value $p.Id -Encoding ascii\n"
         "$p.WaitForExit()\n"
         "Set-Content -LiteralPath $req.rc -Value $p.ExitCode -Encoding ascii")

RANDOM_FILE = ("$f=[IO.File]::Create($req.path);$h=[Security.Cryptography.SHA256]::Create()\n"
               "$r=[Security.Cryptography.RandomNumberGenerator]::Create();$b=New-Object byte[] 1048576\n"
               "for($i=0;$i -lt $req.mib;$i++){$r.GetBytes($b);[void]$h.TransformBlock($b,0,$b.Length,$null,0);$f.Write($b,0,$b.Length)}\n"
               "$f.Close();[void]$h.TransformFinalBlock($b,0,0);-join($h.Hash|ForEach-Object{$_.ToString('x2')})")
# The block arrives gzipped: a repeating 64 KiB block is a few hundred bytes on stdin instead of ~117 KB.
PATTERN_FILE = ("$z=New-Object IO.MemoryStream(,[Convert]::FromBase64String($req.block));$m=New-Object IO.MemoryStream\n"
                "$g=New-Object IO.Compression.GZipStream($z,[IO.Compression.CompressionMode]::Decompress);$g.CopyTo($m);$g.Close()\n"
                "$b=$m.ToArray();$f=[IO.File]::Create($req.path)\n"
                "for($i=0;$i -lt $req.repeat;$i++){$f.Write($b,0,$b.Length)}\n$f.Close()")
TRUNCATE_FILE = "$f=[IO.File]::Open($req.path,'Create');$f.SetLength([long]$req.size);$f.Close()"
# Windows has no SIGSTOP/SIGCONT; ntdll suspends and resumes every thread of the process.
SUSPEND = ("Add-Type -Namespace Pb -Name Ps -MemberDefinition '[DllImport(\"ntdll.dll\")] public static extern int NtSuspendProcess(IntPtr h); "
           "[DllImport(\"ntdll.dll\")] public static extern int NtResumeProcess(IntPtr h);'\n"
           "$p=Get-Process -Id $req.pid\n"
           "if($req.action -eq 'suspend'){[void][Pb.Ps]::NtSuspendProcess($p.Handle)}else{[void][Pb.Ps]::NtResumeProcess($p.Handle)}")

# A one-connection-at-a-time HTTP origin on the device's loopback; its port goes to $req.port_file.
ORIGIN = r"""
$l=New-Object Net.Sockets.TcpListener([Net.IPAddress]::Loopback,[int]$req.port);$l.Start()
[IO.File]::WriteAllText($req.port_file,[string]$l.LocalEndpoint.Port)
$b=[Text.Encoding]::UTF8.GetBytes($req.body)
$h=[Text.Encoding]::ASCII.GetBytes("HTTP/1.1 200 OK`r`nContent-Type: text/html`r`nContent-Length: $($b.Length)`r`nConnection: close`r`n`r`n")
while($true){$c=$l.AcceptTcpClient();try{$c.ReceiveTimeout=2000;$s=$c.GetStream();$r=New-Object byte[] 8192
[void]$s.Read($r,0,8192);$s.Write($h,0,$h.Length);$s.Write($b,0,$b.Length);$s.Flush()}catch{}finally{$c.Close()}}
"""

# The plaintext of the CLI's credentials (config.KeyringStore on Windows: one DPAPI file per secret, named by the
# sha256 of its reference) as {file name: base64 value}. Layout: 'PBKR' 2 1 sha256(ref), then the DPAPI blob of
# 'PBKI' 2 1 sha256(ref) uint32-length value, with entropy "paperboat/windows-keyring/v2\0machine\0" + sha256(ref).
DPAPI_SECRETS = ("Add-Type -AssemblyName System.Security;$o=@{}\n"
                 "Get-ChildItem -LiteralPath (Join-Path $env:LOCALAPPDATA 'Paperboat\\credentials') -Filter *.dpapi -File -ErrorAction SilentlyContinue|ForEach-Object{\n"
                 "$b=[IO.File]::ReadAllBytes($_.FullName);if($b.Length -le 38 -or [Text.Encoding]::ASCII.GetString($b,0,4) -cne 'PBKR'){return}\n"
                 "$e=[Text.Encoding]::ASCII.GetBytes(\"paperboat/windows-keyring/v2`0machine`0\")+$b[6..37]\n"
                 "$p=[Security.Cryptography.ProtectedData]::Unprotect([byte[]]$b[38..($b.Length-1)],[byte[]]$e,'CurrentUser')\n"
                 "$o[$_.BaseName]=[Convert]::ToBase64String([byte[]]$p[42..($p.Length-1)])}\n"
                 "ConvertTo-Json -Compress -InputObject $o")
# Who besides the current user, SYSTEM and Administrators may access $req.path (SIDs, one per line).
OTHER_ACCESS = ("$me=[Security.Principal.WindowsIdentity]::GetCurrent().User.Value\n"
                "(Get-Acl -LiteralPath $req.path).Access|Where-Object{$_.AccessControlType -eq 'Allow'}|ForEach-Object{"
                "$_.IdentityReference.Translate([Security.Principal.SecurityIdentifier]).Value}|"
                "Where-Object{$_ -notin $me,'S-1-5-18','S-1-5-32-544'}|Sort-Object -Unique")

# Ctrl-C at a chosen moment: starts $req.exe in a console of its own, evaluates the PowerShell expression $req.when
# every 5 ms and, the first time it is true, sends CTRL_C to that console (the only signal a Windows console program
# gets from a user). Prints "<fired 0|1> <exit code, or -1 when it had to be killed>".
# Ctrl-BREAK to the target's own console (spark/ctrlc-delivery.md, winpool-1: Ctrl-C reached Go's pb.exe 0 of 9 times in
# every delivery, Ctrl-BREAK 6 of 6). The target runs in a real console (no Hidden window). The caller attaches to it,
# arms a swallow handler AFTER attaching (armed before, the BREAK kills the caller too: rc 58), sends the event to group
# 0 and detaches at once; its own stdout is unusable after AttachConsole, so the answer is a file: "fired seconds rc pid"
# (rc -1: the target is still running; the controller reaps it from a fresh session, never from this attached one:
# taskkill here tears the console down and the snippet exits 1 with an empty stderr).
INTERRUPT = r'''Add-Type -Namespace Pb -Name Con -MemberDefinition '[DllImport("kernel32.dll")] public static extern bool FreeConsole(); [DllImport("kernel32.dll")] public static extern bool AttachConsole(uint p); [DllImport("kernel32.dll")] public static extern bool GenerateConsoleCtrlEvent(uint e, uint g);'
Add-Type -TypeDefinition @"
using System; using System.Runtime.InteropServices;
public static class Swallow {
  public delegate bool HR(int t);
  [DllImport("kernel32.dll")] public static extern bool SetConsoleCtrlHandler(HR h, bool a);
  public static bool Eat(int t){ return true; }
  public static HR keep;
  public static void Arm(){ keep = new HR(Eat); SetConsoleCtrlHandler(keep, true); }
}
"@
$w=[scriptblock]::Create($req.when);$o=@{FilePath=$req.exe;PassThru=$true}
if($req.args){$o.ArgumentList=$req.args}
if($req.stdout){$o.RedirectStandardOutput=$req.stdout;$o.RedirectStandardError=$req.stderr}
$p=Start-Process @o;$null=$p.Handle;$fired=0;$d=(Get-Date).AddSeconds($req.seconds)
while(-not $p.HasExited -and (Get-Date) -lt $d){if(& $w){
[void][Pb.Con]::FreeConsole();if(-not [Pb.Con]::AttachConsole($p.Id)){break}
[void][Swallow]::Arm()
$fired=[int][Pb.Con]::GenerateConsoleCtrlEvent(1,0);[void][Pb.Con]::FreeConsole();break}
Start-Sleep -Milliseconds 5}
$t1=Get-Date;while(-not $p.HasExited -and ((Get-Date)-$t1).TotalMilliseconds -lt [int]$req.exit_ms){Start-Sleep -Milliseconds 200}
$dt=[math]::Round(((Get-Date)-$t1).TotalSeconds,1);if($p.HasExited){$rc=$p.ExitCode}else{$rc=-1}
Set-Content -LiteralPath $req.result -Value "$fired $dt $rc $($p.Id)" -NoNewline'''

# Snippets that change nothing on the device: safe to send again when a session did not answer.
READ_ONLY = (READ, EXISTS, SHA256, SIZE, ENV, SERVICES, PROCESSES, TASKS, SERVICE_PATHS, LISTENING, ALIVE)


def _b64(value):
    return base64.b64encode(value).decode('ascii')


def ps_quote(value):
    return "'" + str(value).replace("'", "''") + "'"


def _text(value):
    return value.decode(errors='replace') if isinstance(value, (bytes, bytearray)) else value or ''


class DeviceError(RuntimeError):
    """A device snippet failed; the message names the step."""


class WindowsDevice:
    path_flavor = pathlib.PureWindowsPath  # tests that run the snippets in a local pwsh use PurePosixPath

    def __init__(self, target=None, pb_exe=None, password=None):
        self.target = target or smoke_value('SMOKE_WINDOWS_SSH')
        self.pb_exe = pb_exe
        self.password = password
        if password is None:
            self.password = os.environ.get('SMOKE_WINDOWS_PASSWORD')
            if self.password is None and target is None:
                self.password = smoke_value('SMOKE_WINDOWS_PASSWORD')
        self._environment = {}

    def ssh_prefix(self, *options):
        ssh = ['ssh', '-o', 'ConnectTimeout=15', '-o', 'ServerAliveInterval=30', '-o', 'StrictHostKeyChecking=accept-new',
               *options]
        return ['sshpass', '-e'] + ssh if self.password else ['ssh', '-o', 'BatchMode=yes'] + ssh[1:]

    def ssh_command(self):
        # PowerShell reads its script from stdin and nothing else does. A script given on the command line that reads
        # stdin itself races PowerShell 5.1, which takes a redirected stdin as pipeline input: whoever loses waits for
        # an end-of-input that Windows OpenSSH does not always deliver (every call hung on some hosted runners).
        return self.ssh_prefix(self.target, 'powershell -NoProfile -NonInteractive -OutputFormat Text -Command -')

    def ssh_environment(self):
        return dict(os.environ, SSHPASS=self.password) if self.password else None

    def snippet(self, step, script, timeout=60, **payload):
        """Run script on the device with $req = payload; return (rc, stdout bytes, stderr bytes)."""
        # The payload goes in short lines: Windows PowerShell 5.1 stalls reading one very long line from an SSH stdin
        # (a 36 KB file write never answered on the Windows device).
        body = _b64(json.dumps(payload).encode())
        # A blank line ends each statement PowerShell reads from stdin.
        stdin = ("$a=@'\n" + _b64(script.encode()) + '\n' + '\n'.join(body[i:i + 4000] for i in range(0, len(body), 4000))
                 + "\n'@ -split \"`r?`n\"\n\n" + BOOTSTRAP + '\n\n')
        try:
            done = subprocess.run(self.ssh_command(), input=stdin.encode(), capture_output=True, timeout=timeout,
                                  env=self.ssh_environment())
        except subprocess.TimeoutExpired as error:
            raise DeviceError('%s: the device did not answer within %ss; check that the Windows device is reachable' %
                              (step, timeout)) from error
        # PowerShell reading its script from stdin can print console-mode escapes (ESC[?1h) ahead of the output.
        return done.returncode, re.sub(rb'\x1b\[[0-9;?]*[a-zA-Z]', b'', done.stdout), done.stderr

    def ps(self, step, script, timeout=60, ok=(0,), **payload):
        if script in READ_ONLY:
            # A session that never answers (seen on the Windows device for a tiny read) or whose ssh itself failed (exit 255: a banner
            # timeout on a hosted runner killed a 20 min transfer check while it polled a job's rc file) is tried again;
            # a read changes nothing. Every attempt is bounded.
            for attempt in range(3):
                try:
                    rc, out, err = self.snippet(step, script, min(timeout, 30) if attempt == 0 else timeout, **payload)
                except DeviceError:
                    if attempt == 2:
                        raise
                    continue
                if rc != 255 or attempt == 2:
                    break
        else:
            rc, out, err = self.snippet(step, script, timeout, **payload)
        if rc not in ok:
            raise DeviceError('%s failed on the device (exit %s): %s' % (step, rc, _text(err).strip()[-300:]))
        return rc, _text(out).strip()

    def run(self, argv, input=None, env=None, timeout=90, cwd=None, text=True, read_delay=0):
        """Run argv[0] on the device like subprocess.run(..., capture_output=True, text=text).

        read_delay seconds pass before anything reads its output: a slow consumer, so the child's pipe backs up."""
        data = input.encode() if isinstance(input, str) else (input or b'')
        with contextlib.ExitStack() as stack:
            staged = ''
            if len(data) > CHUNK:  # too much for the session's stdin: the device reads it from a file
                staged = stack.enter_context(self.temp_dir('pb-input')) / 'stdin'
                staged.write_bytes(data)
                data = b''
            rc, out, err = self.snippet('run ' + pathlib.PureWindowsPath(argv[0]).name, RUN, timeout + 30,
                                    exe=argv[0], args=subprocess.list2cmdline(list(argv[1:])), env=env or {},
                                    cwd=cwd or '', input=_b64(data), input_file=str(staged), timeout_ms=int(timeout * 1000),
                                    delay_ms=int(read_delay * 1000))
        if rc:
            raise DeviceError('run %s failed on the device (exit %s): %s' %
                              (pathlib.PureWindowsPath(argv[0]).name, rc, _text(err).strip()[-300:]))
        try:
            envelope = json.loads(_text(out).strip().splitlines()[-1])
            stdout, stderr = base64.b64decode(envelope['out']), base64.b64decode(envelope['err'])
        except (ValueError, IndexError, KeyError):
            raise DeviceError('run %s returned no result envelope' % argv[0]) from None
        if envelope['timed_out']:
            raise subprocess.TimeoutExpired(argv, timeout, output=stdout, stderr=stderr)
        if not text:
            return subprocess.CompletedProcess(argv, envelope['rc'], stdout, stderr)
        return subprocess.CompletedProcess(argv, envelope['rc'], _text(stdout), _text(stderr))

    def read_bytes(self, path):
        rc, out = self.ps('read %s' % path, READ, ok=(0, MISSING), path=str(path))
        if rc == MISSING:
            raise FileNotFoundError(path)
        return base64.b64decode(out)

    def write_bytes(self, path, data):
        for start in range(0, max(len(data), 1), CHUNK):
            self.ps('write %s' % path, WRITE, path=str(path), data=_b64(data[start:start + CHUNK]), append=start > 0)

    def exists(self, path):
        return self.ps('exists %s' % path, EXISTS, path=str(path))[1] == 'yes'

    def unlink(self, path):
        self.ps('remove %s' % path, UNLINK, path=str(path))

    def mkdir(self, path):
        self.ps('mkdir %s' % path, MKDIR, path=str(path))

    def copy(self, source, target):
        self.ps('copy %s' % source, COPY, source=str(source), target=str(target))

    def sha256(self, path):
        rc, out = self.ps('hash %s' % path, SHA256, ok=(0, MISSING), path=str(path))
        if rc == MISSING:
            raise FileNotFoundError(path)
        return out

    def size(self, path):
        rc, out = self.ps('size %s' % path, SIZE, ok=(0, MISSING), path=str(path))
        if rc == MISSING:
            raise FileNotFoundError(path)
        return int(out)

    def env(self, name):
        if name not in self._environment:
            self._environment[name] = self.ps('environment ' + name, ENV, name=name)[1]
        return self._environment[name]

    def count_in_files(self, directory, pattern, text, recurse=False):
        return int(self.ps('count in %s' % directory, COUNT, dir=str(directory), filter=pattern, text=text,
                           recurse=recurse)[1])

    def files(self, directory, pattern='*'):
        """Names of the files in directory that match the wildcard (not recursive); [] when it does not exist."""
        out = self.ps('list %s' % directory, FILES, dir=str(directory), filter=pattern)[1]
        value = json.loads(out) if out else []
        return [value] if isinstance(value, str) else value

    def completions(self, script, line):
        """What PowerShell offers for line after loading the completion script file (a path on the device)."""
        out = self.ps('powershell completion', COMPLETE, timeout=120, exe=self.pb_exe, path=str(script), line=line)[1]
        return [word for word in out.splitlines()[-1].split(',') if word] if out else []

    def cli_secrets(self):
        """{sha256 hex of the secret's reference: value} of every stored CLI credential; kept in memory only."""
        stored = json.loads(self.ps('read the CLI credentials', DPAPI_SECRETS)[1] or '{}')
        return {name: base64.b64decode(value).decode(errors='replace') for name, value in stored.items()}

    def other_access(self, path):
        """SIDs other than the user, SYSTEM and Administrators that the file's ACL lets in (empty: owner-only)."""
        return self.ps('acl %s' % path, OTHER_ACCESS, path=str(path))[1].split()

    def interrupt_when(self, argv, when, seconds=30, exit_seconds=90, stdout=None, stderr=None):
        """Run argv in its own console and send it Ctrl-BREAK (what interrupts a Go program there) the first time the
        PowerShell expression `when` is true (polled every 5 ms for `seconds`); returns (whether it was sent, exit code
        or -1 if the program had to be killed). The answer goes through a file and a target that outlived the wait is
        stopped from here, a fresh session: see INTERRUPT."""
        # said honestly in the check's output: this is not a Ctrl-C key press (CTRL_C_EVENT never reached pb.exe from this harness, 0 of 9; spark/ctrlc-delivery.md)
        print('interrupt via CTRL_BREAK (a console Ctrl-C key is proven by the terminal Ctrl-C check)', file=sys.stderr, flush=True)
        with self.temp_dir('pb-interrupt') as directory:
            result = directory / 'result.txt'
            self.ps('interrupt ' + pathlib.PureWindowsPath(argv[0]).name, INTERRUPT, timeout=seconds + exit_seconds + 60,
                    exe=argv[0], args=subprocess.list2cmdline(list(argv[1:])), when=when, seconds=seconds,
                    exit_ms=exit_seconds * 1000, stdout=str(stdout) if stdout else None,
                    stderr=str(stderr) if stderr else None, result=str(result))
            fired, _, code, pid = result.read_text().split()
        if int(code) == -1:
            self.stop(int(pid))
        return fired == '1', int(code)

    def matching_lines(self, directory, filter_, pattern):
        """The lines of the files of directory matching the glob filter_ that match the regex pattern (grep)."""
        out = self.ps('lines in %s' % directory, MATCHING_LINES, timeout=120, dir=str(directory), filter=filter_, pattern=pattern)[1]
        return base64.b64decode(out).decode('utf-8', 'replace').splitlines()

    def services(self, pattern='Paperboat*'):
        return self._list('services ' + pattern, SERVICES, pattern=pattern)

    def _list(self, step, script, **payload):
        out = self.ps(step, script, **payload)[1]
        value = json.loads(out) if out else []
        return [value] if isinstance(value, dict) else value

    def service(self, action, pattern):
        """`stop`, `start` or `restart` the one service matching the wildcard (an exact name matches itself) and wait for it
        (needs an elevated session)."""
        assert action in ('stop', 'start', 'restart'), action
        self.ps('%s service %s' % (action, pattern), SERVICE, timeout=180, action=action, pattern=pattern)

    def processes(self, pattern):
        """Processes whose command line matches the regex (pgrep -f). The snippet's own command line is only a
        base64 bootstrap, so it never matches."""
        return self._list('processes ' + pattern, PROCESSES, pattern=pattern)

    def scheduled_tasks(self, path):
        return self._list('tasks ' + path, TASKS, path=path)

    def service_paths(self, pattern):
        """Name and command line (PathName) of the services whose name matches the wildcard."""
        return self._list('service paths ' + pattern, SERVICE_PATHS, pattern=pattern)

    def start(self, argv, directory):
        """Start argv[0] hidden and detached, its standard handles in directory/start.*; return its pid."""
        # 180 s: the first CIM call of a session can take over a minute on a busy Windows machine.
        return int(self.ps('start ' + argv[0], START, timeout=180, exe=argv[0], args=subprocess.list2cmdline(list(argv[1:])),
                           cmdline=subprocess.list2cmdline(list(argv)), dir=str(directory))[1])

    def suspend(self, pid):
        self.ps('suspend %s' % pid, SUSPEND, pid=int(pid), action='suspend')

    def resume(self, pid):
        self.ps('resume %s' % pid, SUSPEND, pid=int(pid), action='resume')

    def stop(self, pid):
        self.ps('stop %s' % pid, STOP, pid=int(pid))

    def alive(self, pid):
        return self.ps('alive %s' % pid, ALIVE, pid=int(pid))[1] == 'yes'

    def spawn(self, argv, directory, env=None):
        """Start argv detached with output in directory/{out,err} and its exit code in directory/rc."""
        directory = RemotePath(self, directory)
        args = subprocess.list2cmdline(list(argv[1:]))
        overlay = ''.join('$env:%s=%s;' % (name, ps_quote(value)) for name, value in (env or {}).items())
        wrapper = _b64((overlay + '$req=@{exe=%s;args=%s;inp=%s;out=%s;err=%s;rc=%s;child=%s};' % tuple(map(ps_quote, (
            argv[0], args, directory / 'start.in', directory / 'out', directory / 'err', directory / 'rc',
            directory / 'child'))) + SPAWN
        ).encode('utf-16-le'))
        pid = self.start(['powershell.exe', '-NoProfile', '-NonInteractive', '-EncodedCommand', wrapper], directory)
        return RemoteProcess(self, pid, directory)

    @contextlib.contextmanager
    def origin(self, body, port=0):
        """An HTTP origin on the device's loopback that answers every request with body; yields its port (a given one
        to start again where an earlier origin stopped)."""
        with self.temp_dir('pb-origin') as directory:
            port_file = directory / 'port'
            script = ('$req=@{port_file=%s;body=%s;port=%d};' % (ps_quote(port_file), ps_quote(body), port) + ORIGIN)
            pid = self.start(['powershell.exe', '-NoProfile', '-NonInteractive', '-EncodedCommand',
                              _b64(script.encode('utf-16-le'))], directory)
            try:
                deadline = time.monotonic() + 30
                while not port_file.exists():
                    if time.monotonic() > deadline:
                        raise DeviceError('origin did not start listening within 30s on the device')
                    time.sleep(0.5)
                yield int(port_file.read_text().strip())
            finally:
                self.stop(pid)

    def cut_network(self, seconds, addresses=None, inbound=True, ports=None, protocols=('TCP',), restart=True):
        """Drop pb.exe's traffic to `addresses`, only those `ports` (of `protocols`, TCP unless told) when given, until release(), or after `seconds`
        when a detached timer on the device removes the rule whatever happens to this controller. restart=False (TCP only)
        leaves every pb.exe running, with its open sessions."""
        if not restart and (not ports or list(protocols) != ['TCP']):
            raise ValueError('only a TCP port cut takes effect without restarting pb.exe')
        if not addresses:  # NET_CUT stops pb.exe: a full cut would kill the client and terminal worker under test
            raise DeviceError('a full network cut on Windows is made on the peer: set SMOKE_PEER_CUT (container_cut.sh HOST CONTAINER)')
        return self._cut(seconds, NET_CUT, addresses, '', dict(addr=list(addresses), inbound=inbound, ports=ports, protos=list(protocols), keep=not restart))

    def cut_peer_udp(self, seconds, addresses):
        """Drop UDP between the device and `addresses` (the peer's: PEER_UDP_CUT) without restarting any pb.exe; same release rules as cut_network."""
        if not addresses:
            raise ValueError('cut_peer_udp needs the peer addresses')
        timer = ''.join('; & route.exe delete %s mask 255.255.255.255 0.0.0.0 if 1' % ps_quote(a) for a in addresses if ':' not in a)
        return self._cut(seconds, PEER_UDP_CUT, addresses, timer, dict(addr=list(addresses)))

    def _cut(self, seconds, script, addresses, timer_extra, request):
        name = 'PaperboatSmoke-cut-' + uuid.uuid4().hex[:12]
        undo = dict(action='remove', name=name, addr=list(addresses or []))
        try:
            self.ps('cut the network', script, action='add', name=name, **request)
        except BaseException:  # a rule made before a later step failed (2026-11-19: the route) must not stay
            self.ps('restore the network', script, **undo)
            raise
        scratch = self.temp_dir('pb-cut')
        try:
            timer = "Start-Sleep %d; Remove-NetFirewallRule -DisplayName '%s' -ErrorAction SilentlyContinue" % (seconds, name) + timer_extra
            self.start(['powershell.exe', '-NoProfile', '-NonInteractive', '-EncodedCommand',
                        _b64(timer.encode('utf-16-le'))], scratch.__enter__())
        except BaseException:
            self.ps('restore the network', script, **undo)
            scratch.__exit__(None, None, None)
            raise
        return NetCut(self, script, undo, scratch)

    def cut_client(self, seconds):
        """Cut pb's own network on this device (CLIENT_CUT_ADD) without restarting any pb.exe, until release(), or after
        `seconds` by a SYSTEM scheduled task on the device whatever happens to this controller and its SSH."""
        try:
            added = json.loads(self.ps('cut the client network', CLIENT_CUT_ADD, timeout=150, name=CLIENT_CUT_NAME,
                                       seconds=int(seconds), lift=CLIENT_CUT_LIFT)[1])
        except BaseException:
            self.ps('restore the client network', CLIENT_CUT_STOP, timeout=150, name=CLIENT_CUT_NAME, lift=CLIENT_CUT_LIFT)
            raise
        return ClientCut(self, added)

    @contextlib.contextmanager
    def udp_blocked(self, allow=(53,)):
        """Outgoing UDP except the `allow` ports (DNS by default) dropped on the device for the duration; removed on every exit path."""
        name = 'PaperboatSmoke-udp-' + uuid.uuid4().hex[:12]
        ranges, low = [], 1
        for port in sorted(allow) + [65536]:
            if port > low:
                ranges.append('%d-%d' % (low, port - 1))
            low = port + 1
        try:
            self.ps('block outgoing UDP', UDP_BLOCK, action='add', name=name, ports=ranges)
            yield
        finally:
            self.ps('unblock outgoing UDP', UDP_BLOCK, action='remove', name=name)

    def listening(self, port):
        return self.ps('listening %s' % port, LISTENING, port=int(port))[1] == 'yes'

    @contextlib.contextmanager
    def forward(self, local_port, host='127.0.0.1'):
        """Reach host:local_port, as the controller reaches it, at 127.0.0.1:<port> on the device (ssh -R); yields
        that port.

        For origins that cannot be a PowerShell listener (recording, WebSocket, TLS, raw TCP): the check keeps
        its own Python server here and pb on the device dials the forwarded port."""
        for _ in range(5):
            port = random.randrange(20000, 60000)
            tunnel = subprocess.Popen(self.ssh_prefix('-N', '-o', 'ExitOnForwardFailure=yes', '-R',
                                                      '127.0.0.1:%d:%s:%d' % (port, host, local_port), self.target),
                                      env=self.ssh_environment(), stdin=subprocess.DEVNULL,
                                      stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            try:
                deadline = time.monotonic() + 20
                while tunnel.poll() is None and not self.listening(port):
                    if time.monotonic() > deadline:
                        raise DeviceError('ssh -R to the device did not open port %d within 20s' % port)
                if tunnel.poll() is None:
                    yield port
                    return
            finally:
                if tunnel.poll() is None:
                    tunnel.terminate()
                    tunnel.wait(timeout=10)
        raise DeviceError('could not forward a port to the device: ssh -R failed 5 times (is TCP forwarding allowed?)')

    def home(self):
        return RemotePath(self, self.env('USERPROFILE'))

    def runtime_dir(self):
        """Where `pb pair` keeps machine-registration.json: statedir.RuntimeDir() on Windows
        (%ProgramData%\\Paperboat\\user\\runtime; cli/internal/hostruntime/statedir paths_windows.go)."""
        return RemotePath(self, self.env('ProgramData')) / 'Paperboat' / 'user' / 'runtime'

    @contextlib.contextmanager
    def temp_dir(self, prefix='pb-smoke'):
        path = RemotePath(self, self.env('TEMP')) / ('%s-%s' % (prefix, uuid.uuid4().hex[:12]))
        path.mkdir()
        try:
            yield path
        finally:
            path.unlink()


class ClientCut:
    """The cut made by WindowsDevice.cut_client: release() lifts it (also when called twice), proof() then shows it held."""

    def __init__(self, device, added):
        self.device, self.added, self.stopped = device, added, None

    def release(self):
        for attempt in range(3):  # lifting twice is harmless; if this session cannot reach the device, its own task lifts the cut
            if self.stopped is not None:
                return
            try:
                self.stopped = json.loads(self.device.ps('restore the client network', CLIENT_CUT_STOP, timeout=150,
                                                         name=CLIENT_CUT_NAME, lift=CLIENT_CUT_LIFT)[1])
            except DeviceError:
                if attempt == 2:
                    raise

    def proof(self):
        """'sent=0 captured=N dropped=M' for the released cut; RuntimeError ('not cut') unless pb's traffic was blocked."""
        def listed(key):  # ConvertTo-Json writes a one-element array as the element and an empty one as null or {}
            values = []
            for part in (self.added, self.stopped):
                value = part.get(key)
                values += value if isinstance(value, list) else [value] if isinstance(value, (int, str)) else []
            return sorted(set(values))
        got = json.loads(self.device.ps('prove the client cut', CLIENT_CUT_PROOF, timeout=240, since=self.added['since'],
                                        until=self.stopped['until'], udp=listed('udp'), tcp=listed('tcp'))[1])
        line = 'sent=%d captured=%d dropped=%d' % (got['sent'], got['captured'], got['dropped'])
        print('client cut: %s' % line, file=sys.stderr, flush=True)
        if not self.stopped['armed']:
            raise RuntimeError('not cut: the failsafe on the device lifted the cut before the check did: ' + line)
        # sent=0 alone also holds for a capture that saw nothing (the SSH session itself must be in it) or an idle pb
        if got['sent'] or not got['captured'] or not got['dropped']:
            raise RuntimeError('not cut: the client cut did not block pb\'s traffic: %s %s' % (line, got.get('leaks') or ''))
        return line


class NetCut:
    """A firewall cut made by WindowsDevice.cut_network or cut_peer_udp; release() lifts it (also when called twice)."""

    def __init__(self, device, script, undo, scratch):
        self.device, self.script, self.undo, self.scratch = device, script, undo, scratch
        self.name = undo['name']

    def release(self):
        if self.scratch is None:
            return
        scratch, self.scratch = self.scratch, None
        try:
            self.device.ps('restore the network', self.script, **self.undo)
        finally:
            scratch.__exit__(None, None, None)  # also removes the timer's directory; the timer is idempotent

    __enter__ = lambda self: self
    __exit__ = lambda self, *exc: self.release()


class RemoteProcess:
    """A process started by WindowsDevice.spawn: read its output so far, wait for its exit code, kill its tree."""

    def __init__(self, device, pid, directory):
        self.device, self.pid, self.directory = device, pid, directory

    def _read(self, name):
        try:
            return (self.directory / name).read_bytes()
        except FileNotFoundError:
            return b''

    def stdout(self):
        return self._read('out')

    def stderr(self):
        return self._read('err')

    def returncode(self):
        value = self._read('rc').decode().strip()
        return int(value) if value else None

    def wait(self, timeout, interval=2):
        deadline = time.monotonic() + timeout
        while self.returncode() is None:
            if time.monotonic() > deadline:
                raise subprocess.TimeoutExpired(str(self.directory), timeout, output=self.stdout(), stderr=self.stderr())
            time.sleep(interval)
        return self.returncode()

    def child_pid(self):
        """The pid of pb itself (self.pid is the wrapper that waits for it)."""
        deadline = time.monotonic() + 30
        while time.monotonic() < deadline:
            value = self._read('child').decode().strip()
            if value:
                return int(value)
            time.sleep(.5)
        raise DeviceError('the spawned process did not report its pid within 30s')

    def kill(self):
        self.device.stop(self.pid)


class RemotePath:
    """The part of pathlib.Path the checks use, executed on the device."""

    def __init__(self, device, path):
        self.device, self.path = device, device.path_flavor(str(path))

    def __truediv__(self, name):
        return RemotePath(self.device, self.path / name)

    def __str__(self):
        return str(self.path)

    def __eq__(self, other):
        return isinstance(other, RemotePath) and self.path == other.path

    @property
    def name(self):
        return self.path.name

    @property
    def parent(self):
        return RemotePath(self.device, self.path.parent)

    def read_bytes(self):
        return self.device.read_bytes(self)

    def read_text(self):
        return self.read_bytes().decode()

    def write_bytes(self, data):
        self.device.write_bytes(self, data)

    def write_text(self, value):
        self.write_bytes(value.encode())

    def exists(self):
        return self.device.exists(self)

    def mkdir(self, mode=None, parents=True, exist_ok=True):
        self.device.mkdir(self)

    def unlink(self, missing_ok=True):
        self.device.unlink(self)

    def write_pattern(self, block, repeat):
        self.device.ps('write pattern %s' % self, PATTERN_FILE, timeout=300, path=str(self), block=_b64(gzip.compress(block)),
                       repeat=repeat)

    def write_random(self, size):
        """Random bytes of the given size (whole MiB), made on the device; returns their sha256."""
        assert size % (1 << 20) == 0
        return self.device.ps('write random %s' % self, RANDOM_FILE, timeout=600, path=str(self), mib=size >> 20)[1]

    def truncate(self, size):
        self.device.ps('truncate %s' % self, TRUNCATE_FILE, path=str(self), size=size)

    def chmod(self, mode):
        """Owner-only (no group/other bits): drop inherited entries and grant the current user alone, as pb's
        owner-only file checks require on Windows. Other modes change nothing."""
        if mode & 0o077 == 0:
            self.device.ps('owner-only %s' % self, OWNER_ONLY, path=str(self))

    def enrollment_token_file(self):
        """The ACL pb pair requires of an enrollment token file: SYSTEM and the current user only."""
        self.device.ps('token-file %s' % self, TOKEN_FILE, path=str(self))

    def private(self):
        """The ACL pb gives its own private files and requires of a credential reference (a key, known_hosts)."""
        self.device.ps('private %s' % self, PRIVATE, path=str(self))

    def sha256(self):
        return self.device.sha256(self)

    def tree_hashes(self):
        """{relative path with /: sha256} of every file below this directory."""
        listed = json.loads(base64.b64decode(self.device.ps('hash tree %s' % self, TREE, timeout=300, path=str(self))[1]))
        return {item['p']: item['h'] for item in listed}

    def size(self):
        return self.device.size(self)


class WindowsPb:
    """An executable on the device (pb.exe unless exe names another); str() is its path, run_remote() runs it there."""

    def __init__(self, device, exe=None):
        self.device, self.exe = device, exe or device.pb_exe

    def __str__(self):
        return self.exe

    def run_remote(self, arguments, input=None, env=None, timeout=180, text=True, read_delay=0):
        return self.device.run([self.exe, *arguments], input=input, env=env, timeout=timeout, text=text,
                               read_delay=read_delay)


class LocalJob:
    """pb as a local child with output in temp files (the Unix side of winhost.job); SIGINT is Ctrl-C."""

    def __init__(self, argv):
        self.output, self.errors = tempfile.TemporaryFile(), tempfile.TemporaryFile()
        self.process = subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=self.output, stderr=self.errors)

    def stdout(self, limit=(1 << 20) + 1):
        return os.pread(self.output.fileno(), limit, 0)

    def stderr(self):
        return os.pread(self.errors.fileno(), 1 << 20, 0)

    def poll(self):
        return self.process.poll()

    def interrupt(self):
        self.process.send_signal(signal.SIGINT)

    def suspend(self):
        self.process.send_signal(signal.SIGSTOP)

    def resume(self):
        self.process.send_signal(signal.SIGCONT)

    def wait(self, timeout):
        return self.process.wait(timeout=timeout)

    def terminate(self):
        """SIGTERM, so pb ends its own children (pb ssh's ssh client); killed after 15 s."""
        self.process.terminate()
        try:
            self.process.wait(timeout=15)
        except subprocess.TimeoutExpired:
            self.kill()

    def kill(self):
        self.process.kill()
        self.process.wait()

    def close(self):
        self.output.close()
        self.errors.close()


class RemoteJob:
    """pb.exe on the Windows device with output read from files there. A hidden Windows process gets no Ctrl-C."""

    def __init__(self, device, argv, env=None):
        self.device, self.scratch = device, device.temp_dir('pb-job')
        self.process = device.spawn(argv, self.scratch.__enter__(), env)

    def stdout(self, limit=(1 << 20) + 1):
        return self.process.stdout()[:limit]

    def stderr(self):
        return self.process.stderr()[:1 << 20]

    def poll(self):
        return self.process.returncode()

    def interrupt(self):
        raise RuntimeError('Ctrl-C cannot be delivered to a hidden Windows process')

    def suspend(self):
        self.device.suspend(self.process.child_pid())

    def resume(self):
        self.device.resume(self.process.child_pid())

    def wait(self, timeout):
        try:
            return self.process.wait(timeout, interval=1)
        except subprocess.TimeoutExpired as error:
            raise subprocess.TimeoutExpired(error.cmd, timeout) from None

    def kill(self):
        self.process.kill()

    terminate = kill  # taskkill /T ends the whole tree

    def close(self):
        self.scratch.__exit__(None, None, None)


def job(binary, arguments):
    """Start `pb <arguments>` in the background: a RemoteJob for the device's pb.exe, else a LocalJob."""
    if hasattr(binary, 'device'):
        return RemoteJob(binary.device, [str(binary), *arguments])
    return LocalJob([str(binary), *arguments])


def terminal_argv(binary, arguments, cwd=None, announce=None):
    """argv for a local pty harness (terminal_lifecycle.Terminal) to run `pb <arguments>` interactively (cwd: a directory of the device).

    On the device it is `ssh -tt`, so Windows OpenSSH gives pb.exe a ConPTY and the harness drives that console.
    sshpass reads the password from SSHPASS: pass terminal_env(binary) to that child only.
    announce: a line the device prints right before it starts pb.exe (a local pb has no such delay and prints none)."""
    if not hasattr(binary, 'device'):
        return [str(binary), *arguments]
    target = binary.device
    command = "& %s %s" % (ps_quote(binary), ' '.join(ps_quote(word) for word in arguments))
    if announce is not None:
        command = "Write-Output %s; %s" % (ps_quote(announce), command)
    if cwd is not None:  # the device directory pb starts in (pb new opens its terminal there)
        command = "Set-Location -LiteralPath %s; %s" % (ps_quote(cwd), command)
    return target.ssh_prefix('-tt', target.target, 'powershell -NoProfile -NonInteractive -Command ' + subprocess.list2cmdline([command]))


def terminal_env(binary):
    """Extra environment for the terminal_argv child alone; the password never enters this process's environment."""
    target = getattr(binary, 'device', None)
    return {'SSHPASS': target.password} if target is not None and target.password else {}


# The pb commands that install, replace or remove this machine's setup or sign-in.
REAL_HOME_VERBS = {'install', 'pair', 'reset', 'uninstall', 'login', 'logout'}


def refuse_real_home(arguments, env=None):
    """Refuse a local pb command that changes the setup of the account running the check, unless the caller said this
    host is the device under test (PB_SMOKE_ALLOW_REAL_HOME=1; smoke.sh and the container suites set it there).
    2026-11-22: a check without a device reset the controller's own pb and wiped its ~/.config/paperboat."""
    words = [str(a) for a in arguments]
    position = 0
    while position < len(words) and words[position].startswith('-'):
        position += 2 if words[position] in ('--config', '--workspace', '--server') else 1
    verb = words[position:position + 2]
    if verb[:1] in (['auth'], ['service']):
        verb = verb[1:]
    if not verb or verb[0] not in REAL_HOME_VERBS:
        return
    env = os.environ if env is None else env
    if env.get('PB_SMOKE_ALLOW_REAL_HOME') == '1':
        return
    real = pathlib.Path(pwd.getpwuid(os.getuid()).pw_dir)
    home = pathlib.Path(env.get('HOME') or real)
    places = [(home, real)] + [(pathlib.Path(env.get(name) or home / default), real / default) for name, default in (
        ('XDG_CONFIG_HOME', '.config'), ('XDG_STATE_HOME', '.local/state'),
        ('XDG_DATA_HOME', '.local/share'), ('XDG_CACHE_HOME', '.cache'))]
    for place, own in places:
        if place.resolve() == own.resolve():
            raise RuntimeError('refusing `pb %s` in the real home of %s on this host: run it on a device, in a container or '
                               'with its own HOME (PB_SMOKE_ALLOW_REAL_HOME=1 when this host is the device under test)'
                               % (verb[0], real))


def run_pb(binary, arguments, timeout):
    """pb to completion with bytes output (stdout/stderr/returncode), here or on the device."""
    if hasattr(binary, 'run_remote'):
        return binary.run_remote(arguments, timeout=timeout, text=False)
    refuse_real_home(arguments)
    return subprocess.run([str(binary), *arguments], capture_output=True, timeout=timeout)


def pb_text(binary, arguments, input=None, timeout=None, env=None, stdin=None):
    """pb to completion like subprocess.run(..., capture_output=True, text=True), here or on the device (where env
    is an overlay on the device's own environment and stdin is always what `input` holds, then end of input)."""
    if hasattr(binary, 'run_remote'):
        return binary.run_remote(arguments, input=input, env=env, timeout=timeout or 180)
    refuse_real_home(arguments, env)
    return subprocess.run([str(binary), *arguments], input=input, stdin=stdin, capture_output=True, text=True,
                          timeout=timeout, env=env)


WINDOWS, WINDOWS_TEAMMATE = 'windows', 'windows-teammate'


def is_side(command):
    """Whether a check's --owner-cmd/--member-cmd names the Windows device instead of a Unix command line:
    `windows` is pb.exe as the device's own account, `windows-teammate` as its second signed-in profile."""
    return command in (WINDOWS, WINDOWS_TEAMMATE)


def side_run(command, arguments, input=None, timeout=180):
    """Run pb.exe on the device for is_side(command), with no shell quoting; a text CompletedProcess."""
    prefix, env = [], None
    if not device():
        raise RuntimeError('the side `%s` is the Windows device: set PB_SMOKE_WINDOWS_PB to its pb.exe' % command)
    if command == WINDOWS_TEAMMATE:
        from teammate_profile import environment, profile_root
        prefix, env = ['--config', str(profile_root() / 'config.json')], environment(profile_root())
    return pb_path().run_remote([*prefix, *arguments], input=input, env=env, timeout=timeout)


@contextlib.contextmanager
def workdir(prefix):
    """A scratch directory on the device under test: a RemotePath there, else a local Path."""
    target = device()
    if target:
        with target.temp_dir(prefix) as directory:
            yield directory
    else:
        with tempfile.TemporaryDirectory(prefix=prefix) as directory:
            yield pathlib.Path(directory)


def device_path(value):
    """A path named on the command line of a check: it lives on the device under test (RemotePath) or here."""
    target = device()
    return RemotePath(target, value) if target else pathlib.Path(value)


def copy_file(source, target):
    if isinstance(target, RemotePath):
        target.device.copy(source, target)
    else:
        shutil.copy2(source, target)
        os.chmod(target, 0o700)


def write_pattern(path, block, repeat):
    """block repeated `repeat` times, without sending a large file over SSH."""
    if isinstance(path, RemotePath):
        path.write_pattern(block, repeat)
    else:
        path.write_bytes(block * repeat)


def write_random(path, size):
    """Random bytes (whole MiB); returns their sha256 hex."""
    if isinstance(path, RemotePath):
        return path.write_random(size)
    digest = hashlib.sha256()
    with path.open('wb') as handle:
        for _ in range(size >> 20):
            block = os.urandom(1 << 20)
            digest.update(block)
            handle.write(block)
    return digest.hexdigest()


def truncate(path, size):
    """A sparse file of the given size."""
    if isinstance(path, RemotePath):
        path.truncate(size)
    else:
        with path.open('wb') as handle:
            handle.truncate(size)


def device():
    """The Windows device when PB_SMOKE_WINDOWS_PB is set, else None (the check runs on a Unix device)."""
    exe = os.environ.get('PB_SMOKE_WINDOWS_PB')
    if not exe:
        return None
    path = pathlib.PureWindowsPath(exe)
    if not path.is_absolute() or path.name.lower() != 'pb.exe':
        raise ValueError('PB_SMOKE_WINDOWS_PB must be an absolute Windows pb.exe path')
    return _device(exe)


@functools.lru_cache(maxsize=None)
def _device(exe):  # one object per exe so its environment lookups are cached
    return WindowsDevice(pb_exe=exe)


def journal_when(path, on, off=()):
    """interrupt_when expression: the JSON file at path has every key of `on` true and every key of `off` not true."""
    tests = ['$j.%s' % key for key in on] + ['-not $j.%s' % key for key in off]
    return ("$j=try{Get-Content -Raw -LiteralPath %s -ErrorAction Stop|ConvertFrom-Json}catch{$null};$j -and %s"
            % (ps_quote(path), ' -and '.join(tests)))


def true_argv():
    """The command that exits 0 on this device itself, for `pb exec <this machine> -- ...`."""
    return ['cmd', '/c', 'exit', '0'] if device() else ['true']


def pb_path():
    """Replaces Path('/usr/local/bin/pb') in the checks."""
    target = device()
    return WindowsPb(target) if target else pathlib.Path(os.environ.get('PAPERBOAT_SMOKE_PB') or '/usr/local/bin/pb')


def which(name):
    """shutil.which on the device under test: the tool as a runnable WindowsPb there, a Path here, None if absent."""
    target = device()
    if target:
        found = target.ps('which ' + name, WHICH, name=name)[1]
        return WindowsPb(target, found) if found else None
    found = shutil.which(name)
    return pathlib.Path(found) if found else None


def runtime_dir(default):
    target = device()
    return target.runtime_dir() if target else default


_JSONC = re.compile(r'"(?:[^"\\]|\\.)*"|//[^\n]*|/\*.*?\*/|,(?=\s*[}\]])', re.S)


def loads_jsonc(text):
    """json.loads for what `pb policy get` prints: HuJSON (// and /* */ comments, trailing commas), since the .jsonc format change."""
    return json.loads(_JSONC.sub(lambda found: found[0] if found[0][0] == '"' else ('' if found[0] == ',' else ' '), text))
