# Provision the ephemeral Windows Server Core E2E guest for ATC over WinRM.
#
# Runs once, unattended, from the specialize pass as SYSTEM (see
# Autounattend.xml), so no interactive logon is involved. The guest is a
# throwaway QEMU VM on a user-mode NAT network: the only inbound path is the
# host forward tcp::5985, and the disk is discarded after the job.
#
# Keep this script non-interactive and idempotent enough to be re-run by hand.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

Write-Host "ATC: enabling WinRM on $env:COMPUTERNAME ($([Environment]::OSVersion.VersionString))"

# PowerShell remoting creates the HTTP listener on 5985 and the firewall
# rules. -SkipNetworkProfileCheck keeps it working while the NAT adapter is
# still classified as a Public network.
Enable-PSRemoting -SkipNetworkProfileCheck -Force

# NTLM is the default transport; Basic is enabled for manual `curl`/test
# tooling and AllowUnencrypted because the listener is plain HTTP (5985).
Set-Item -Path WSMan:\localhost\Service\Auth\Basic -Value $true
Set-Item -Path WSMan:\localhost\Service\Auth\Negotiate -Value $true
Set-Item -Path WSMan:\localhost\Service\AllowUnencrypted -Value $true
# The service inventory payload is large; the default 500 KB envelope can
# truncate it.
Set-Item -Path WSMan:\localhost\MaxEnvelopeSizekb -Value 4096

# A local administrator logging on over the network gets a filtered token
# unless this is set, which would make service mutations fail with access
# denied even though atc-test is in Administrators.
$systemPolicy = 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System'
New-ItemProperty -Path $systemPolicy -Name LocalAccountTokenFilterPolicy `
  -Value 1 -PropertyType DWord -Force | Out-Null

# The NAT adapter starts as "Public"; mark it Private when it is up so the
# standard WinRM rules apply.
Get-NetConnectionProfile -ErrorAction SilentlyContinue |
  Set-NetConnectionProfile -NetworkCategory Private -ErrorAction SilentlyContinue

# Keep the guest awake and stop Windows Update from rebooting it in the middle
# of the smoke test.
powercfg /change standby-timeout-ac 0
powercfg /change hibernate-timeout-ac 0
Set-Service -Name wuauserv -StartupType Disabled -ErrorAction SilentlyContinue
Stop-Service -Name wuauserv -Force -ErrorAction SilentlyContinue

# Defender real-time scanning slows the install and can hold files open while
# the disk is cached; the guest handles no untrusted input.
Set-MpPreference -DisableRealtimeMonitoring $true -ErrorAction SilentlyContinue

# Record that provisioning ran; useful when debugging a hung install through
# the cached disk.
Set-Content -Path C:\atc-winrm-ready.txt -Value "WinRM provisioned $(Get-Date -Format o)"

Write-Host 'ATC: WinRM is enabled on port 5985'
