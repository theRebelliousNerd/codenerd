# Build Prompt Corpus Database
# This script generates the embedded prompt_corpus.db for JIT prompt compilation.
#
# Source of truth for built-in prompt atoms is `internal/prompt/atoms/`.
#
# Usage:
#   .\build\build_prompt_corpus.ps1
#   .\build\build_prompt_corpus.ps1 -SkipEmbeddings  # For faster testing
#
# Prerequisites:
#   - Set GEMINI_API_KEY environment variable, or
#   - Configure .nerd/config.json with genai_api_key

param(
    [switch]$SkipEmbeddings = $false
)

$ErrorActionPreference = "Stop"

Write-Host "==================================================" -ForegroundColor Cyan
Write-Host "  Building Prompt Corpus Database" -ForegroundColor Cyan
Write-Host "==================================================" -ForegroundColor Cyan
Write-Host ""

# The Go builder stages, validates, and publishes the database atomically.
$repoRoot = Split-Path -Parent $PSScriptRoot
$includeDir = (Join-Path $repoRoot "sqlite_headers").Replace('\', '/')
$previousCgoFlags = $env:CGO_CFLAGS
$output = "internal/core/defaults/prompt_corpus.db"

Push-Location -LiteralPath $repoRoot
try {
    $env:CGO_CFLAGS = ('{0} -I "{1}"' -f $previousCgoFlags, $includeDir).Trim()
    $buildArgs = @(
        "run"
        "-tags=sqlite_vec"
        "./cmd/tools/prompt_builder"
        "-input", "internal/prompt/atoms"
        "-output", $output
    )
    if ($SkipEmbeddings) {
        $buildArgs += "-skip-embeddings"
        Write-Host "[INFO] Skipping embedding generation (testing mode)" -ForegroundColor Yellow
    }

    Write-Host "[INFO] Running prompt builder..." -ForegroundColor Green
    # Preserve the native exit code even if the caller enables native command errors.
    $PSNativeCommandUseErrorActionPreference = $false
    & go @buildArgs
    $builderExit = $LASTEXITCODE
    if ($builderExit -ne 0) {
        Write-Host "[ERROR] Prompt builder failed with exit code $builderExit" -ForegroundColor Red
        exit $builderExit
    }

    Write-Host "[SUCCESS] Prompt corpus database built successfully" -ForegroundColor Green
    Write-Host "Output: $output" -ForegroundColor Gray
} finally {
    $env:CGO_CFLAGS = $previousCgoFlags
    Pop-Location
}
