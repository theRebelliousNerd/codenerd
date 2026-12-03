# Offline command-line fixture. Run with PowerShell from any directory.
$ErrorActionPreference = "Stop"

$temp = Join-Path ([System.IO.Path]::GetTempPath()) ("codenerd wrapper " + [Guid]::NewGuid().ToString("N"))
$checkout = Join-Path $temp "checkout with spaces"
$fixtureBuild = Join-Path $checkout "build"
$outside = Join-Path $temp "outside"
$previousFlags = $env:CGO_CFLAGS
$previousPath = $env:PATH
$previousLocation = Get-Location
New-Item -ItemType Directory -Path $fixtureBuild, $outside, (Join-Path $checkout "sqlite_headers") | Out-Null
$wrapper = Join-Path $fixtureBuild "build_prompt_corpus.ps1"
Copy-Item -LiteralPath (Join-Path $PSScriptRoot "build_prompt_corpus.ps1") -Destination $wrapper

try {
    Set-Location -LiteralPath $outside
    $env:CGO_CFLAGS = "-O2"
    $fakeExit = 19
    $calls = [System.Collections.Generic.List[object]]::new()
    function go {
        $calls.Add(@{
            Location = (Get-Location).Path
            Flags = $env:CGO_CFLAGS
            Arguments = @($args)
        })
        $global:LASTEXITCODE = $fakeExit
    }

    & $wrapper -SkipEmbeddings
    if ($LASTEXITCODE -ne 19) { throw "Builder failure exit code was lost." }
    if ((Get-Location).Path -ne $outside -or $env:CGO_CFLAGS -ne "-O2") {
        throw "Failure did not restore the caller's environment."
    }

    $fakeExit = 0
    & $wrapper
    if ($LASTEXITCODE -ne 0) { throw "Successful builder did not return zero." }
    if ((Get-Location).Path -ne $outside -or $env:CGO_CFLAGS -ne "-O2") {
        throw "Success did not restore the caller's environment."
    }
    if ($calls.Count -ne 2) { throw "Expected two native builder invocations." }

    $include = (Join-Path $checkout "sqlite_headers").Replace('\', '/')
    $expectedFlags = '-O2 -I "{0}"' -f $include
    $expectedArgs = @(
        "run", "-tags=sqlite_vec", "./cmd/tools/prompt_builder",
        "-input", "internal/prompt/atoms", "-output", "internal/core/defaults/prompt_corpus.db"
    )
    for ($i = 0; $i -lt $calls.Count; $i++) {
        $call = $calls[$i]
        $expected = if ($i -eq 0) { $expectedArgs + "-skip-embeddings" } else { $expectedArgs }
        if ($call.Location -ne $checkout -or $call.Flags -ne $expectedFlags) {
            throw "Invocation did not use the fixture checkout and its quoted header path."
        }
        if (($call.Arguments -join [char]0) -cne ($expected -join [char]0)) {
            throw "Unexpected native builder arguments: $($call.Arguments -join ' ')"
        }
    }
    Remove-Item Function:go
    $nativeBin = Join-Path $temp "native bin"
    New-Item -ItemType Directory -Path $nativeBin | Out-Null
    $env:PATH = $nativeBin + [System.IO.Path]::PathSeparator + $previousPath
    $windows = [System.Environment]::OSVersion.Platform -eq "Win32NT"
    $stub = Join-Path $nativeBin $(if ($windows) { "go.cmd" } else { "go" })

    foreach ($preference in @($false, $true)) {
        $PSNativeCommandUseErrorActionPreference = $preference
        foreach ($expectedExit in @(19, 0)) {
            if ($windows) {
                Set-Content -LiteralPath $stub -Encoding ascii -Value "@exit /b $expectedExit"
            } else {
                Set-Content -LiteralPath $stub -Encoding ascii -Value "#!/bin/sh`nexit $expectedExit"
                [System.IO.File]::SetUnixFileMode($stub, [System.IO.UnixFileMode]"UserRead, UserWrite, UserExecute")
            }
            $nativeCommand = Get-Command go
            if ($nativeCommand.CommandType -ne "Application" -or $nativeCommand.Source -ne $stub) {
                throw "The native builder fixture did not resolve to its temporary executable."
            }

            & $wrapper -SkipEmbeddings
            if ($LASTEXITCODE -ne $expectedExit) {
                throw "Native builder exit code $expectedExit was lost with the preference set to $preference."
            }
            if ($PSNativeCommandUseErrorActionPreference -ne $preference -or
                (Get-Location).Path -ne $outside -or $env:CGO_CFLAGS -ne "-O2") {
                throw "Native builder execution did not restore the caller's state."
            }
        }
    }

    $env:PATH = $outside
    if (Get-Command go -ErrorAction SilentlyContinue) {
        throw "The missing builder fixture resolved an unexpected executable."
    }
    try {
        & $wrapper -SkipEmbeddings
        throw "A missing Go builder was accepted."
    } catch [System.Management.Automation.CommandNotFoundException] {
        if ((Get-Location).Path -ne $outside -or $env:CGO_CFLAGS -ne "-O2" -or
            $PSNativeCommandUseErrorActionPreference -ne $true) {
            throw "A missing builder did not restore the caller's state."
        }
    }
    Write-Host "Prompt corpus wrapper fixture passed."
} finally {
    $env:CGO_CFLAGS = $previousFlags
    $env:PATH = $previousPath
    Set-Location -LiteralPath $previousLocation.Path
    Remove-Item -LiteralPath $temp -Recurse -Force
}
