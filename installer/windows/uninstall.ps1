[CmdletBinding()]
param()

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot/common.ps1"
Assert-FoxOrdinaryUser
Uninstall-FoxWebUSB
