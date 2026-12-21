<#
.SYNOPSIS
  ATC hardware-test Windows VM post-install.

.DESCRIPTION
  Runs once at first logon from the ATCAUTO CD (see autounattend.xml.in). It
  installs the virtio drivers and qemu-guest-agent from the virtio-win ISO,
  configures the static address, and enables WinRM (HTTP 5985) restricted to
  the lab subnet. The last thing it writes is C:\atc\post-install.done, which
  recreate.sh treats (together with WinRM answering) as install completion.

  The atc-test password is never passed here; this script needs no credential.
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)][string]$IPAddress,
    [int]$PrefixLength = 24,
    [Parameter(Mandatory = $true)][string]$Gateway
)

$ErrorActionPreference = 'Stop'
$logFile = 'C:\atc-postinstall.log'

function Write-Log {
    param([string]$Message)
    $line = '{0} {1}' -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), $Message
    Write-Host $line
    Add-Content -Path $logFile -Value $line -Encoding utf8
}

# Find a CD-ROM drive that contains a marker path.
function Find-CdRom {
    param([string]$Probe)
    Get-CimInstance Win32_LogicalDisk -Filter 'DriveType=5' |
        Select-Object -ExpandProperty DeviceID |
        Where-Object { Test-Path (Join-Path $_ $Probe) } |
        Select-Object -First 1
}

Write-Log 'post-install: start'
New-Item -ItemType Directory -Path 'C:\atc' -Force | Out-Null
Copy-Item -LiteralPath $PSCommandPath -Destination 'C:\atc\post-install.ps1' -Force
Set-Content -Path 'C:\atc\post-install.params' -Value ("IP={0}/{1} GW={2}" -f $IPAddress, $PrefixLength, $Gateway)

$media = Find-CdRom 'post-install.ps1'
$virtio = Find-CdRom 'viostor'
if (-not $virtio) { $virtio = Find-CdRom 'guest-agent' }
Write-Log ("media={0} virtio={1}" -f $media, $virtio)
if (-not $virtio) { throw 'virtio-win ISO not found on any CD-ROM drive' }

# ---------------------------------------------------------------- drivers
# The ISO ships one directory per Windows release; Server 2025 is 2k25 with
# 2k22 as the oldest supported fallback. pnputil installs the driver on any
# matching device that is already present.
foreach ($driver in @('viostor', 'NetKVM', 'Balloon', 'vioserial')) {
    foreach ($os in @('2k25', '2k22', 'w11', 'w10')) {
        $dir = Join-Path $virtio "$driver\$os\amd64"
        if (-not (Test-Path $dir)) { continue }
        $inf = Get-ChildItem -Path $dir -Filter '*.inf' -ErrorAction SilentlyContinue | Select-Object -First 1
        if ($inf) {
            Write-Log ("pnputil {0}" -f $inf.FullName)
            & pnputil.exe /add-driver $inf.FullName /install 2>&1 | Out-String | Add-Content -Path $logFile -Encoding utf8
            break
        }
    }
}

# ---------------------------------------------------------------- guest agent
$agentMsi = Get-ChildItem -Path (Join-Path $virtio 'guest-agent') -Filter 'qemu-ga-x86_64.msi' -ErrorAction SilentlyContinue |
    Select-Object -First 1
if ($agentMsi) {
    Write-Log ("qemu-guest-agent {0}" -f $agentMsi.FullName)
    Start-Process msiexec.exe -ArgumentList @('/i', ('"{0}"' -f $agentMsi.FullName), '/qn', '/norestart') -Wait
    Start-Service -Name 'qemu-ga' -ErrorAction SilentlyContinue
} else {
    Write-Log 'qemu-guest-agent MSI not found on the virtio ISO'
}

& pnputil.exe /scan-devices 2>&1 | Out-String | Add-Content -Path $logFile -Encoding utf8

# ---------------------------------------------------------------- network
# The adapter can take a few seconds to appear after the driver is installed.
$nic = $null
for ($i = 0; $i -lt 12 -and -not $nic; $i++) {
    $nic = Get-NetAdapter -Physical -ErrorAction SilentlyContinue |
        Where-Object { $_.InterfaceDescription -match 'VirtIO' } |
        Select-Object -First 1
    if (-not $nic) {
        $nic = Get-NetAdapter -ErrorAction SilentlyContinue |
            Where-Object { $_.InterfaceDescription -match 'VirtIO' } |
            Select-Object -First 1
    }
    if (-not $nic) { Start-Sleep -Seconds 5 }
}
if (-not $nic) { throw 'virtio network adapter not found after driver install' }
Write-Log ("nic={0} ({1})" -f $nic.Name, $nic.InterfaceDescription)

Get-NetConnectionProfile -InterfaceIndex $nic.ifIndex -ErrorAction SilentlyContinue |
    Set-NetConnectionProfile -NetworkCategory Private -ErrorAction SilentlyContinue
Get-NetIPAddress -InterfaceIndex $nic.ifIndex -AddressFamily IPv4 -ErrorAction SilentlyContinue |
    Remove-NetIPAddress -Confirm:$false -ErrorAction SilentlyContinue
Get-NetRoute -InterfaceIndex $nic.ifIndex -DestinationPrefix '0.0.0.0/0' -ErrorAction SilentlyContinue |
    Remove-NetRoute -Confirm:$false -ErrorAction SilentlyContinue
Set-NetIPInterface -InterfaceIndex $nic.ifIndex -Dhcp Disabled -ErrorAction SilentlyContinue
New-NetIPAddress -InterfaceIndex $nic.ifIndex -IPAddress $IPAddress -PrefixLength $PrefixLength -DefaultGateway $Gateway | Out-Null
Set-DnsClientServerAddress -InterfaceIndex $nic.ifIndex -ServerAddresses $Gateway
Write-Log ("address {0}/{1} gw {2}" -f $IPAddress, $PrefixLength, $Gateway)

# ---------------------------------------------------------------- WinRM
# HTTP 5985, NTLM/Basic, firewall restricted to the lab subnet. Retried a few
# times because the listener needs the network stack to be up.
$winrmOk = $false
for ($attempt = 1; $attempt -le 5 -and -not $winrmOk; $attempt++) {
    try {
        Enable-PSRemoting -SkipNetworkProfileCheck -Force 2>&1 |
            Out-String | Add-Content -Path $logFile -Encoding utf8
        Set-Item WSMan:\localhost\Service\Auth\Basic -Value $true
        Set-Item WSMan:\localhost\Service\AllowUnencrypted -Value $true
        Set-NetFirewallRule -DisplayGroup 'Windows Remote Management' -RemoteAddress '10.8.10.0/24' -ErrorAction SilentlyContinue
        # Local admin accounts get a filtered token over the network, which
        # makes WinRM authorization fail (event 192, error 5) without this.
        & reg.exe add 'HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System' `
            /v LocalAccountTokenFilterPolicy /t REG_DWORD /d 1 /f | Out-Null
        Restart-Service WinRM
        $winrmOk = $true
    } catch {
        Write-Log ("WinRM attempt {0} failed: {1}" -f $attempt, $_.Exception.Message)
        Start-Sleep -Seconds 15
    }
}
if (-not $winrmOk) { throw 'could not enable WinRM' }
Write-Log ("WinRM enabled on {0}:{1}" -f $IPAddress, 5985)

# The guest no longer needs the unattended password copy or auto logon.
Remove-Item -Path 'C:\Windows\Panther\unattend.xml' -Force -ErrorAction SilentlyContinue
Remove-Item -Path 'C:\Windows\Panther\unattend\unattend.xml' -Force -ErrorAction SilentlyContinue
Set-ItemProperty -Path 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon' -Name AutoAdminLogon -Value 0 -ErrorAction SilentlyContinue

# Completion marker: recreate.sh only treats the install as finished when
# WinRM answers AND this file exists.
Set-Content -Path 'C:\atc\post-install.done' -Value (Get-Date -Format s)
Write-Log 'post-install: done'
