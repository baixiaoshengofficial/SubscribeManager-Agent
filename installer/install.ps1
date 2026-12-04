param(
    [Parameter(Mandatory = $true)]
    [ValidatePattern('^(https://|http://(127\.0\.0\.1|localhost):)[a-zA-Z0-9:/._\[\]%-]+$')]
    [string]$Server,
    [Parameter(Mandatory = $true)]
    [ValidatePattern('^[0-9a-f-]{36}\.[A-Za-z0-9_-]{43}$')]
    [string]$Token,
    [string]$Assets,
    [ValidatePattern('^[0-9a-fA-F:., ]*$')]
    [string]$AllowPrivate = ''
)
$ErrorActionPreference = 'Stop'
$release = 'https://github.com/baixiaoshengofficial/SubscribeManager-Agent/releases/download/@VERSION@'
if ($Assets) {
    if (!$Assets.StartsWith($Server + '/api/agent-install/', [StringComparison]::Ordinal)) {
        throw 'Use the installation address from your SubscribeManager.'
    }
    $release = $Assets
}
$target = switch ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()) {
    'X64' { 'windows-amd64' }
    'Arm64' { 'windows-arm64' }
    default { throw 'This Windows architecture does not have an Agent build.' }
}
$root = Join-Path $env:LOCALAPPDATA 'SubscribeManager Agent'
$staging = Join-Path ([System.IO.Path]::GetTempPath()) ('sm-agent-' + [Guid]::NewGuid().ToString())
$task = 'SubscribeManager Agent'
$executable = Join-Path $root 'subscribemanager-agent.exe'
$tokenPath = Join-Path $root 'token'
New-Item $staging -ItemType Directory | Out-Null
try {
    $filename = "subscribemanager-agent-$target.exe"
    $download = Join-Path $staging $filename
    $sums = Join-Path $staging 'SHA256SUMS'
    Invoke-WebRequest -UseBasicParsing "$release/SHA256SUMS" -OutFile $sums
    Invoke-WebRequest -UseBasicParsing "$release/$filename" -OutFile $download
    $entry = Get-Content $sums | Where-Object { ($_ -split '\s+')[1] -eq $filename }
    if ((Get-FileHash $download).Hash -ne ($entry -split '\s+')[0]) {
        throw 'Agent checksum validation failed.'
    }

    $existing = Get-ScheduledTask -TaskName $task -ErrorAction SilentlyContinue
    if ($existing -and $existing.State -eq 'Running') {
        Stop-ScheduledTask -TaskName $task
        for ($i = 0; $i -lt 20; $i++) {
            if ((Get-ScheduledTask -TaskName $task).State -ne 'Running') { break }
            Start-Sleep -Milliseconds 250
        }
    }
    New-Item $root -ItemType Directory -Force | Out-Null
    Copy-Item $download $executable -Force
    Set-Content -LiteralPath $tokenPath -Value $Token -Encoding ASCII

    $user = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
    $principal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive
    $trigger = New-ScheduledTaskTrigger -AtLogOn -User $user
    $action = New-ScheduledTaskAction -Execute $executable -Argument ('--server "{0}" --token-file "{1}" --allow-private "{2}"' -f $Server, $tokenPath, $AllowPrivate)
    $settings = New-ScheduledTaskSettingsSet -StartWhenAvailable -ExecutionTimeLimit ([TimeSpan]::Zero) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
    Register-ScheduledTask -TaskName $task -Principal $principal -Trigger $trigger -Action $action -Settings $settings -Force | Out-Null
    Start-ScheduledTask -TaskName $task
    Write-Output 'Agent installed. Check its status in SubscribeManager.'
}
finally {
    Remove-Item -LiteralPath $staging -Recurse -Force
}
