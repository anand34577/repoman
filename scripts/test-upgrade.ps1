<#
  The Windows counterpart of test-upgrade.sh: last release, upgrade, backup, restore, uninstall.
  DESTRUCTIVE: for throw-away machines (CI) only.
#>
param([Parameter(Mandatory)][string]$Archive)
$ErrorActionPreference = 'Stop'
if ($env:CI -ne 'true') { throw 'refusing to run outside CI: this deletes the installed RepoMan and its data' }
$base = 'http://localhost:8081'; $data = "$env:ProgramData\RepoMan"; $exe = "$env:ProgramFiles\RepoMan\repoman.exe"
$work = New-Item -ItemType Directory (Join-Path $env:RUNNER_TEMP ([guid]::NewGuid()))
function Step($s) { Write-Host "`n==> $s" }
function Installer($zip, $dir) { Expand-Archive $zip (Join-Path $work $dir); (Get-ChildItem (Join-Path $work $dir) -Recurse -Filter install.ps1)[0].FullName }
function Put($f) { curl.exe -sS --fail-with-body -u "admin:$pass" --upload-file "$work\$f" "$base/repository/raw-hosted/$f"; if ($LASTEXITCODE) { throw "upload of $f failed" } }
function Intact($files) {
  foreach ($f in $files) {
    curl.exe -sSf -o "$work\got" "$base/repository/raw-hosted/$f"
    if ($LASTEXITCODE -or (Get-FileHash "$work\got").Hash -ne (Get-FileHash "$work\$f").Hash) { throw "$f is lost or damaged" }
  }
  Write-Host "intact: $files"
}
foreach ($f in 'before', 'after') { $b = [byte[]]::new(300000); [Random]::new().NextBytes($b); [IO.File]::WriteAllBytes("$work\$f", $b) }

Step 'install the last release'
gh release download --repo anand34577/repoman --pattern '*_windows_amd64.zip' --dir $work
if ($LASTEXITCODE) { throw 'download failed' }
& (Installer (Get-ChildItem $work -Filter 'repoman_*_windows_amd64.zip')[0].FullName 'old')
$old = & $exe version
$text = Get-Content "$data\initial-admin-password"
$pass = ($text | ForEach-Object { if ($_ -match '[Pp]assword[^:]*:\s*(\S+)') { $Matches[1] } } | Select-Object -First 1)
if (-not $pass) { $pass = ($text | Select-Object -First 1).Trim() }
Put 'before'

Step "upgrade from $old"
$new = Installer (Resolve-Path $Archive).Path 'new'
& $new
if ((& $exe version) -eq $old) { throw 'the version did not change' }
Intact @('before')
Put 'after'
if (@(Get-ChildItem "$data\backups" -Directory).Count -ne 1) { throw 'no copy of the database was made before the upgrade' }

Step 'backup while the server runs, then restore it'
& $exe backup --data-dir $data "$work\backup"
if ($LASTEXITCODE) { throw 'backup failed' }
Stop-Service RepoMan
Remove-Item -Recurse -Force "$data\repoman.db*", "$data\blobs"
Copy-Item -Recurse -Force "$work\backup\*" $data
Start-Service RepoMan
foreach ($i in 1..30) { & $exe healthcheck 2>$null; if (-not $LASTEXITCODE) { break }; Start-Sleep 1 }
Intact @('before', 'after')

Step 'uninstall keeps the data'
& $new -Uninstall
if (-not (Test-Path "$data\repoman.db") -or (Get-Service RepoMan -ErrorAction SilentlyContinue)) { throw 'uninstall is wrong' }
Write-Host "`nall steps passed"
exit 0
