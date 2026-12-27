[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)] [string] $HostBinary,
    [Parameter(Mandatory = $true)] [string] $LibUSB
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot/common.ps1"
Assert-FoxOrdinaryUser
Install-FoxWebUSB $HostBinary $LibUSB
