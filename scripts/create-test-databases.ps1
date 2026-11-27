param([ValidateSet('base','extended')][string]$Suite='base')
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
$OutputEncoding = [Console]::OutputEncoding
$labRoot = Split-Path -Parent $PSScriptRoot
Set-Location -LiteralPath $labRoot
$labRelativeOutput = if ($Suite -eq 'extended') { 'data/testlab-v2' } else { 'data/testlab' }
$labOutput = Join-Path $labRoot $labRelativeOutput
[IO.Directory]::CreateDirectory($labOutput) | Out-Null
$labStatusFile = Join-Path $labOutput 'setup-status.json'
$labLogFile = Join-Path $labOutput 'setup.log'
function Save-LabStatus([string]$state, [string]$message) {
    $record = [ordered]@{ state=$state; message=$message; updated_at=[DateTimeOffset]::Now.ToString('o') }
    [IO.File]::WriteAllText($labStatusFile, ($record | ConvertTo-Json), [Text.UTF8Encoding]::new($false))
}
$labPasswordPointer = [IntPtr]::Zero
try {
    $Host.UI.RawUI.WindowTitle = 'SQL Agent - 创建复杂场景测试数据库'
    Save-LabStatus 'waiting_credentials' 'Waiting for local MySQL administrator input.'
    $labCount = if ($Suite -eq 'extended') { 3 } else { 5 }
    Write-Host "将创建 $labCount 个全新测试数据库，并给现有应用账号授予这些库的只读权限。"
    Write-Host '不会改动已有业务库。密码不会写入日志或项目文件。'
    $labExecutable = Join-Path $labOutput 'seedlab.exe'
    if (-not (Test-Path -LiteralPath $labExecutable)) { throw "请先构建 $labRelativeOutput/seedlab.exe。" }
    $labSucceeded = $false
    for ($labAttempt = 1; $labAttempt -le 3; $labAttempt++) {
        Save-LabStatus 'waiting_credentials' 'Waiting for local MySQL administrator input.'
        $labAdminName = Read-Host 'MySQL 管理员用户名（直接回车使用 root）'
        if ([string]::IsNullOrWhiteSpace($labAdminName)) { $labAdminName = 'root' }
        $labSecurePassword = Read-Host 'MySQL 管理员密码（请勿输入 SQL Agent 网页登录密码）' -AsSecureString
        $labPasswordPointer = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($labSecurePassword)
        $env:SQL_LAB_ADMIN_USER = $labAdminName
        $env:SQL_LAB_ADMIN_PASSWORD = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($labPasswordPointer)
        Save-LabStatus 'running' 'Creating and verifying synthetic databases.'
        & $labExecutable -apply -suite $Suite -out $labRelativeOutput 2>&1 | Tee-Object -FilePath $labLogFile
        $labExitCode = $LASTEXITCODE
        [Environment]::SetEnvironmentVariable('SQL_LAB_ADMIN_PASSWORD', $null, 'Process')
        [Environment]::SetEnvironmentVariable('SQL_LAB_ADMIN_USER', $null, 'Process')
        [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($labPasswordPointer)
        $labPasswordPointer = [IntPtr]::Zero
        $labSecurePassword.Dispose()
        if ($labExitCode -eq 0) { $labSucceeded = $true; break }
        $labLogText = [IO.File]::ReadAllText($labLogFile)
        if ($labLogText -match 'connect to configured MySQL: MySQL error 1045' -and $labAttempt -lt 3) {
            Write-Host 'MySQL 管理员登录失败，未建库。请重新核对账号、密码和登录限制。' -ForegroundColor Yellow
            continue
        }
        break
    }
    if (-not $labSucceeded) { throw "数据库初始化未完成，请查看 $labRelativeOutput/setup.log。" }
    Save-LabStatus 'completed' "$labCount synthetic databases created, verified and registered for admin."
    Write-Host '建库、数据检查和应用连接注册已完成。' -ForegroundColor Green
} catch {
    Save-LabStatus 'failed' 'Setup failed. Inspect setup.log; existing business databases were not changed.'
    Write-Host $_.Exception.Message -ForegroundColor Red
} finally {
    [Environment]::SetEnvironmentVariable('SQL_LAB_ADMIN_PASSWORD', $null, 'Process')
    [Environment]::SetEnvironmentVariable('SQL_LAB_ADMIN_USER', $null, 'Process')
    if ($labPasswordPointer -ne [IntPtr]::Zero) { [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($labPasswordPointer) }
    if ($null -ne $labSecurePassword) { $labSecurePassword.Dispose() }
    Read-Host '按回车关闭窗口' | Out-Null
}
