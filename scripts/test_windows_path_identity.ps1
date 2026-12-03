param([switch]$Full)
$ErrorActionPreference = 'Stop'
# The native exit code is the verdict. PowerShell 7.4+ can otherwise throw
# before a caller's nonzero exit reaches LASTEXITCODE handling.
$PSNativeCommandUseErrorActionPreference = $false
if (-not $IsWindows) { throw 'This reproducer requires Windows short file names.' }
Add-Type @'
using System.Text;
using System.Runtime.InteropServices;
public static class CodeNerdShortPath {
    [DllImport("kernel32.dll", CharSet=CharSet.Unicode, SetLastError=true)]
    public static extern uint GetShortPathName(string path, StringBuilder result, uint length);
    [DllImport("kernel32.dll", CharSet=CharSet.Unicode, SetLastError=true)]
    public static extern uint GetLongPathName(string path, StringBuilder result, uint length);
}
'@
$repoRoot = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
$probeRoot = Join-Path ([IO.Path]::GetTempPath()) ('codenerd-path-identity-' + [guid]::NewGuid().ToString('N'))
$prior = @{
    TEMP = $env:TEMP
    TMP = $env:TMP
    GOTMPDIR = $env:GOTMPDIR
    CGO_ENABLED = $env:CGO_ENABLED
    CGO_CFLAGS = $env:CGO_CFLAGS
    GOFLAGS = $env:GOFLAGS
}
New-Item -ItemType Directory -Path $probeRoot | Out-Null
try {
    $buffer = [Text.StringBuilder]::new(4096)
    $length = [CodeNerdShortPath]::GetShortPathName($probeRoot, $buffer, $buffer.Capacity)
    if ($length -eq 0 -or $length -ge $buffer.Capacity) { throw 'Cannot resolve short path.' }
    $shortRoot = $buffer.ToString()
    $longBuffer = [Text.StringBuilder]::new(4096)
    $length = [CodeNerdShortPath]::GetLongPathName($probeRoot, $longBuffer, $longBuffer.Capacity)
    if ($length -eq 0 -or $length -ge $longBuffer.Capacity) { throw 'Cannot resolve long path.' }
    if ($shortRoot -eq $longBuffer.ToString()) { throw '8.3 names unavailable on this volume; no alias test was run.' }

    $headerBuffer = [Text.StringBuilder]::new(4096)
    $length = [CodeNerdShortPath]::GetShortPathName((Join-Path $repoRoot 'sqlite_headers'), $headerBuffer, $headerBuffer.Capacity)
    if ($length -eq 0 -or $length -ge $headerBuffer.Capacity) { throw 'Cannot resolve SQLite header path.' }

    $env:TEMP = $shortRoot
    $env:TMP = $shortRoot
    $env:GOTMPDIR = $shortRoot
    $env:CGO_ENABLED = '1'
    # GetShortPathName can return the original header path on a volume
    # without an alias for the checkout. Go splits CGO_CFLAGS into fields.
    $env:CGO_CFLAGS = '-I "{0}"' -f $headerBuffer.ToString().Replace('\', '/')
    $packages = @('./internal/browser/security', './internal/browser/specs', './internal/session', './internal/system', './internal/tools/...', './internal/world')
    $timeoutArgs = @()
    if ($Full) {
        $packages = @('./...')
        # The Go timer covers the entire package. On Windows the campaign
        # suite reached the ten-minute default during its 100-cycle soak.
        $timeoutArgs = @('-timeout=20m')
        # A nonempty blank overrides even a GOFLAGS set with go env -w.
        # An inherited -run, -skip or -short can hide unexecuted tests.
        $env:GOFLAGS = ' '
    }

    Push-Location -LiteralPath $repoRoot
    try {
        Write-Host "Testing through short-path TEMP and GOTMPDIR: $shortRoot"
        $testTimer = [Diagnostics.Stopwatch]::StartNew()
        & go test -p 2 -count=1 -tags sqlite_vec @timeoutArgs @packages
        $testExit = $LASTEXITCODE
        $testTimer.Stop()
        Write-Host ('Go test exited {0} after {1:F1}s.' -f $testExit, $testTimer.Elapsed.TotalSeconds)
    } finally { Pop-Location }
} finally {
    foreach ($name in $prior.Keys) {
        if ($null -eq $prior[$name]) {
            Remove-Item -LiteralPath "Env:$name" -ErrorAction SilentlyContinue
        } else {
            Set-Item -LiteralPath "Env:$name" -Value $prior[$name]
        }
    }
    # Delete only the empty directory. Leave artifacts for inspection, and
    # keep a cleanup error from replacing the native test verdict.
    try {
        if (Test-Path -LiteralPath $probeRoot -PathType Container) {
            if (Get-ChildItem -LiteralPath $probeRoot -Force | Select-Object -First 1) {
                Write-Host "Retained test artifacts: $probeRoot"
            } else {
                [IO.Directory]::Delete($probeRoot)
            }
        }
    } catch {
        Write-Warning "Could not clean probe directory $probeRoot. $_"
    }
}
exit $testExit
