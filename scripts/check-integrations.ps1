param(
    [switch]$LangSmith,
    [switch]$Vector,
    [switch]$Qdrant,
    [switch]$StartQdrant
)
$ErrorActionPreference = 'Stop'
$projectRoot = Split-Path -Parent $PSScriptRoot
Push-Location -LiteralPath $projectRoot
try {
    if ($StartQdrant) {
        & docker compose --profile vector up -d qdrant
        if ($LASTEXITCODE -ne 0) { throw 'Qdrant startup failed.' }
    }
    $goCommand = Get-Command go -ErrorAction SilentlyContinue
    if (-not $goCommand) { throw 'Go executable was not found. Install Go and add it to PATH.' }
    $goPath = $goCommand.Source
    $arguments = @('run', './cmd/integrations')
    if ($LangSmith) { $arguments += '-langsmith' }
    if ($Vector) { $arguments += '-vector' }
    if ($Qdrant -or $StartQdrant) { $arguments += '-qdrant' }
    & $goPath @arguments
    if ($LASTEXITCODE -ne 0) { throw 'Integration check did not pass. See the credential-free diagnostic above.' }
} finally {
    Pop-Location
}
