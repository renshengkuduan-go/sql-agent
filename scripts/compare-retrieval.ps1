param(
    [string]$Catalog = 'testdata/sqlagent/orders_catalog.json',
    [string]$Dataset = 'testdata/sqlagent/orders_memory_cases.json',
    [string]$Memory = 'testdata/sqlagent/orders_memory.json'
)
$ErrorActionPreference = 'Stop'
$projectRoot = Split-Path -Parent $PSScriptRoot
Push-Location -LiteralPath $projectRoot
try {
    $goCommand = Get-Command go -ErrorAction SilentlyContinue
    if (-not $goCommand) { throw 'Go executable was not found. Install Go and add it to PATH.' }
    $goPath = $goCommand.Source
    $common = @('run','./cmd/eval','-retrieval-only','-catalog',$Catalog,'-dataset',$Dataset,'-memory',$Memory)
    & $goPath @common -retrieval-mode lexical -out data/evaluations/lexical-baseline.json
    if ($LASTEXITCODE -ne 0) { throw 'Keyword baseline failed.' }
    & $goPath @common -retrieval-mode hybrid -out data/evaluations/hybrid-candidate.json
    if ($LASTEXITCODE -ne 0) { throw 'Hybrid comparison incomplete. Check embedding configuration and vector fallbacks; do not interpret fallback output as hybrid success.' }
    $baseline = Get-Content -LiteralPath data/evaluations/lexical-baseline.json -Raw | ConvertFrom-Json
    $candidate = Get-Content -LiteralPath data/evaluations/hybrid-candidate.json -Raw | ConvertFrom-Json
    foreach ($field in @('dataset_hash','catalog_hash','seed_memory_hash')) {
        if ($baseline.$field -ne $candidate.$field) { throw "Incompatible comparison input: $field" }
    }
    [pscustomobject]@{ Mode='lexical'; Cases=@($baseline.cases).Count; Top1=$baseline.top1_hit_rate; HitAt2=$baseline.hit_rate; MRR=$baseline.mrr; VectorFallbacks=0 }
    [pscustomobject]@{ Mode='hybrid'; Cases=@($candidate.cases).Count; Top1=$candidate.top1_hit_rate; HitAt2=$candidate.hit_rate; MRR=$candidate.mrr; VectorFallbacks=$candidate.vector_fallbacks }
    Write-Output 'Recall only. SQL result accuracy was not measured.'
} finally {
    Pop-Location
}
