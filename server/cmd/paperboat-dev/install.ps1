# install.sh of this folder, for Windows.
& {
  Set-StrictMode -Version Latest
  $ErrorActionPreference = 'Stop'
  $ProgressPreference = 'SilentlyContinue'
  $server = '{{server}}'
  [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
  $arch = if ("$env:PROCESSOR_ARCHITEW6432$env:PROCESSOR_ARCHITECTURE" -match 'ARM64') { 'arm64' } else { 'amd64' }
  $token = [string]$env:PB_TOKEN
  Remove-Item Env:PB_TOKEN -ErrorAction SilentlyContinue
  $dir = Join-Path ([IO.Path]::GetFullPath([IO.Path]::GetTempPath())) ('Paperboat\install-' + [guid]::NewGuid().ToString('N'))
  New-Item -ItemType Directory -Force -Path $dir | Out-Null
  try {
    Write-Host "Downloading pb for windows/$arch (the first time it is built, which can take some minutes)"
    $download = Join-Path $dir 'pb.exe'
    Invoke-WebRequest -UseBasicParsing -Uri "$server/pb-windows-$arch" -OutFile $download -TimeoutSec 900
    $raw = & $download install --json --server $server
    if ($LASTEXITCODE -ne 0) { throw "pb installer: pb install failed: $raw" }
    $pb = [string]((-join $raw) | ConvertFrom-Json).data.executable
    Write-Host "Installed pb to $pb"
    $arguments = @('--server', $server)
    if (-not $token -and -not $env:PB_RECIPE) { & $pb login @arguments }
    else {
      if ($env:PB_NAME) { $arguments += @('--name', [string]$env:PB_NAME) }
      if (-not $env:PB_RECIPE) {
        $file = Join-Path $dir 'token'
        [IO.File]::WriteAllText($file, $token, [Text.Encoding]::ASCII)
        $user = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
        $security = New-Object Security.AccessControl.FileSecurity
        $security.SetSecurityDescriptorSddlForm('O:' + $user + 'D:P(A;;FA;;;SY)(A;;FA;;;' + $user + ')')
        Set-Acl -LiteralPath $file -AclObject $security
        $arguments += @('--enrollment-token-file', $file)
      }
      & $pb pair @arguments
    }
    if ($LASTEXITCODE -ne 0) { throw 'pb installer: pb is installed, but this computer was not added; see above.' }
  } finally { Remove-Item -LiteralPath $dir -Recurse -Force -ErrorAction SilentlyContinue }
}
