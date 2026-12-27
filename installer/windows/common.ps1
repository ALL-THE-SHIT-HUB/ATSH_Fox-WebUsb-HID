$FoxRegistryPath = 'Software\Mozilla\NativeMessagingHosts\fox_webusb'
$FoxExtensionId = 'fox-webusb@all-the-shit-hub.github'

function Get-AbsoluteFileSystemPath([string] $Path) {
    if ($Path -notmatch '^(?:[a-z]:[\\/]|[\\/]{2}[^\\/]+[\\/][^\\/]+)') {
        throw "An absolute Windows path is required: $Path"
    }
    return [IO.Path]::GetFullPath($Path)
}

function Get-FileAttributes([string] $Path) {
    try { return [IO.File]::GetAttributes($Path) }
    catch [IO.FileNotFoundException] { return $null }
    catch [IO.DirectoryNotFoundException] { return $null }
}

function Test-RegularFile([string] $Path) {
    $attributes = Get-FileAttributes $Path
    if ($null -eq $attributes) { return $false }
    if ($attributes -band ([IO.FileAttributes]::Directory -bor [IO.FileAttributes]::ReparsePoint)) {
        throw "Not a regular file: $Path"
    }
    return $true
}

function Get-FoxPaths {
    $base = Get-AbsoluteFileSystemPath $env:LOCALAPPDATA
    $directory = [IO.Path]::Combine($base, 'FoxWebUSB')
    $attributes = Get-FileAttributes $directory
    if ($null -ne $attributes -and (
        -not ($attributes -band [IO.FileAttributes]::Directory) -or
        ($attributes -band [IO.FileAttributes]::ReparsePoint)
    )) { throw "Not an ordinary installation directory: $directory" }
    return @{
        Directory = $directory
        Binary = [IO.Path]::Combine($directory, 'fox-webusb-host.exe')
        Dll = [IO.Path]::Combine($directory, 'libusb-1.0.dll')
        Manifest = [IO.Path]::Combine($directory, 'fox_webusb.json')
        Marker = [IO.Path]::Combine($directory, '.fox-webusb-owner.json')
    }
}

function Get-FoxManifest($Paths) {
    return [ordered]@{
        name = 'fox_webusb'
        description = 'Fox WebUSB native host'
        path = $Paths.Binary
        type = 'stdio'
        allowed_extensions = @($FoxExtensionId)
    }
}

function Test-JsonProperties($Object, [string[]] $Names) {
    if ($Object -isnot [PSCustomObject] -or @($Object.PSObject.Properties).Count -ne $Names.Count) { return $false }
    foreach ($name in $Names) {
        $property = $Object.PSObject.Properties[$name]
        if ($null -eq $property -or $property.Name -cne $name) { return $false }
    }
    return $true
}

function Get-JsonFile([string] $Path) {
    return ,([IO.File]::ReadAllText($Path, [Text.UTF8Encoding]::new($false, $true)) | ConvertFrom-Json)
}

function Test-FoxManifest([string] $Path, $Expected) {
    $actual = Get-JsonFile $Path
    if (-not (Test-JsonProperties $actual @($Expected.Keys))) { return $false }
    foreach ($property in @('name', 'description', 'path', 'type')) {
        if ($actual.$property -isnot [string] -or $actual.$property -cne $Expected[$property]) { return $false }
    }
    return ($actual.allowed_extensions -is [array] -and $actual.allowed_extensions.Count -eq 1 -and
        $actual.allowed_extensions[0] -is [string] -and $actual.allowed_extensions[0] -ceq $Expected.allowed_extensions[0])
}

function Get-FoxHash([string] $Path) {
    return (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash
}

function Get-OwnedFoxFiles($Paths) {
    $existing = @{}
    if (-not (Test-RegularFile $Paths.Marker)) { return $existing }
    $marker = Get-JsonFile $Paths.Marker
    if (-not (Test-JsonProperties $marker @('manifest', 'host_sha256', 'dll_sha256')) -or
        $marker.manifest -isnot [string] -or $marker.manifest -cne $Paths.Manifest -or
        $marker.host_sha256 -isnot [string] -or $marker.host_sha256 -cnotmatch '^[A-F0-9]{64}$' -or
        $marker.dll_sha256 -isnot [string] -or $marker.dll_sha256 -cnotmatch '^[A-F0-9]{64}$') {
        throw "Existing ownership marker conflicts: $($Paths.Marker)"
    }
    foreach ($pair in @(@($Paths.Binary, $marker.host_sha256), @($Paths.Dll, $marker.dll_sha256))) {
        if (Test-RegularFile $pair[0]) {
            if ((Get-FoxHash $pair[0]) -cne $pair[1]) { throw "Existing file conflicts: $($pair[0])" }
            $existing[$pair[0]] = $true
        }
    }
    if (Test-RegularFile $Paths.Manifest) {
        if (-not (Test-FoxManifest $Paths.Manifest (Get-FoxManifest $Paths))) {
            throw "Existing native messaging manifest conflicts: $($Paths.Manifest)"
        }
        $existing[$Paths.Manifest] = $true
    }
    $existing[$Paths.Marker] = $true
    return $existing
}

function Test-RegistryDefault($Key, [string] $Manifest) {
    $names = $Key.GetValueNames()
    return ($Key.SubKeyCount -eq 0 -and $names.Count -eq 1 -and $names[0] -ceq '' -and
        $Key.GetValueKind('') -eq [Microsoft.Win32.RegistryValueKind]::String -and
        [string]::Equals($Key.GetValue(''), $Manifest, [StringComparison]::OrdinalIgnoreCase))
}

function Get-FoxRegistryRoot {
    return [Microsoft.Win32.Registry]::CurrentUser
}

function Test-FoxRegistration([string] $Manifest) {
    $key = (Get-FoxRegistryRoot).OpenSubKey($FoxRegistryPath)
    if ($null -eq $key) { return $false }
    try {
        if ($key.ValueCount -eq 0 -and $key.SubKeyCount -eq 0) { return $false }
        if (-not (Test-RegistryDefault $key $Manifest)) { throw "Existing native host registration conflicts: HKCU\$FoxRegistryPath" }
        return $true
    } finally { $key.Dispose() }
}

function Remove-NewRegistryKeys($Created, [string] $Manifest) {
    $root = Get-FoxRegistryRoot
    for ($index = $Created.Count - 1; $index -ge 0; $index--) {
        $path = $Created[$index]
        $key = $root.OpenSubKey($path)
        if ($null -eq $key) { continue }
        try {
            $empty = $key.SubKeyCount -eq 0 -and $key.ValueCount -eq 0
            $ours = $path -ceq $FoxRegistryPath -and (Test-RegistryDefault $key $Manifest)
        } finally { $key.Dispose() }
        if ($empty -or $ours) { $root.DeleteSubKey($path, $false) }
    }
}

function New-FoxRegistration([string] $Manifest) {
    $created = [Collections.Generic.List[string]]::new()
    $root = Get-FoxRegistryRoot
    $path = ''
    try {
        foreach ($segment in $FoxRegistryPath.Split('\')) {
            if ($path -eq '') { $path = $segment } else { $path += "\$segment" }
            $key = $root.OpenSubKey($path)
            if ($null -ne $key) {
                $key.Dispose()
                if ($path -ceq $FoxRegistryPath) {
                    $key = $root.OpenSubKey($path, $true)
                    try {
                        if ($key.ValueCount -ne 0 -or $key.SubKeyCount -ne 0) { throw "Existing native host registration conflicts: HKCU\$path" }
                        $key.SetValue('', $Manifest, [Microsoft.Win32.RegistryValueKind]::String)
                    } finally { $key.Dispose() }
                }
                continue
            }
            $key = $root.CreateSubKey($path)
            $created.Add($path)
            try {
                if ($path -ceq $FoxRegistryPath) {
                    $key.SetValue('', $Manifest, [Microsoft.Win32.RegistryValueKind]::String)
                }
            } finally { $key.Dispose() }
        }
    } catch {
        Remove-NewRegistryKeys $created $Manifest
        throw
    }
}

function Remove-FoxRegistration([string] $Manifest) {
    if (Test-FoxRegistration $Manifest) {
        (Get-FoxRegistryRoot).DeleteSubKey($FoxRegistryPath, $false)
    }
}

function New-FoxTemporaryPath([string] $Directory) {
    return [IO.Path]::Combine($Directory, ".fox-webusb-$([Guid]::NewGuid().ToString('N'))")
}

function Write-FoxJson([string] $Path, $Data) {
    [IO.File]::WriteAllText($Path, (($Data | ConvertTo-Json -Compress) + "`n"), [Text.UTF8Encoding]::new($false))
}

function Remove-FoxTemporaryFiles($Paths) {
    foreach ($path in $Paths) {
        try { [IO.File]::Delete($path) }
        catch { Write-Warning "Could not remove temporary file ${path}: $_" }
    }
}

function Restore-FoxFiles($Changes, $Temporary) {
    $failures = [Collections.Generic.List[string]]::new()
    for ($index = $Changes.Count - 1; $index -ge 0; $index--) {
        $change = $Changes[$index]
        try {
            if ($null -eq $change.Backup) {
                [IO.File]::Delete($change.Path)
            } elseif ($change.Removed) {
                [IO.File]::Move($change.Backup, $change.Path)
            } else {
                [IO.File]::Replace($change.Backup, $change.Path, [System.Management.Automation.Language.NullString]::Value)
            }
        } catch {
            if ($null -ne $change.Backup) { $null = $Temporary.Remove($change.Backup) }
            $failures.Add("$($change.Path): $_ (backup: $($change.Backup))")
        }
    }
    if ($failures.Count -ne 0) { throw "Rollback failed: $($failures -join '; ')" }
}

function Install-FoxWebUSB([string] $HostBinary, [string] $LibUSB) {
    $HostBinary = Get-AbsoluteFileSystemPath $HostBinary
    $LibUSB = Get-AbsoluteFileSystemPath $LibUSB
    if (-not (Test-RegularFile $HostBinary)) { throw "Host binary does not exist: $HostBinary" }
    if (-not (Test-RegularFile $LibUSB)) { throw "libusb DLL does not exist: $LibUSB" }
    $paths = Get-FoxPaths
    $existing = Get-OwnedFoxFiles $paths
    $registered = Test-FoxRegistration $paths.Manifest
    if ($existing.Count -eq 0 -and ($registered -or (Test-RegularFile $paths.Binary) -or
        (Test-RegularFile $paths.Dll) -or (Test-RegularFile $paths.Manifest))) {
        throw 'Existing files or registration are not owned by this installer'
    }
    $null = [IO.Directory]::CreateDirectory($paths.Directory)
    $temporary = [Collections.Generic.List[string]]::new()
    $changes = [Collections.Generic.List[hashtable]]::new()
    try {
        $staged = [ordered]@{}
        foreach ($path in @($paths.Binary, $paths.Dll, $paths.Marker, $paths.Manifest)) {
            $staged[$path] = New-FoxTemporaryPath $paths.Directory
            $temporary.Add($staged[$path])
        }
        foreach ($pair in @(@($HostBinary, $paths.Binary), @($LibUSB, $paths.Dll))) {
            $stage = $staged[$pair[1]]
            [IO.File]::Copy($pair[0], $stage)
            [IO.File]::SetAttributes($stage, [IO.FileAttributes]::Normal)
        }
        Write-FoxJson $staged[$paths.Marker] ([ordered]@{
            manifest = $paths.Manifest
            host_sha256 = Get-FoxHash $staged[$paths.Binary]
            dll_sha256 = Get-FoxHash $staged[$paths.Dll]
        })
        Write-FoxJson $staged[$paths.Manifest] (Get-FoxManifest $paths)
        foreach ($path in $staged.Keys) {
            $backup = $null
            if ($existing.ContainsKey($path)) {
                $backup = New-FoxTemporaryPath $paths.Directory
                $temporary.Add($backup)
                [IO.File]::Replace($staged[$path], $path, $backup)
            } else {
                [IO.File]::Move($staged[$path], $path)
            }
            $changes.Add(@{ Path = $path; Backup = $backup; Removed = $false })
        }
        if (-not $registered) { New-FoxRegistration $paths.Manifest }
    } catch {
        Restore-FoxFiles $changes $temporary
        throw
    } finally { Remove-FoxTemporaryFiles $temporary }
}

function Uninstall-FoxWebUSB {
    $paths = Get-FoxPaths
    $existing = Get-OwnedFoxFiles $paths
    if ($existing.Count -eq 0) { return }
    $registered = Test-FoxRegistration $paths.Manifest
    $temporary = [Collections.Generic.List[string]]::new()
    $changes = [Collections.Generic.List[hashtable]]::new()
    try {
        foreach ($path in @($paths.Manifest, $paths.Binary, $paths.Dll, $paths.Marker)) {
            if ($existing.ContainsKey($path)) {
                $backup = New-FoxTemporaryPath $paths.Directory
                $temporary.Add($backup)
                [IO.File]::Move($path, $backup)
                $changes.Add(@{ Path = $path; Backup = $backup; Removed = $true })
            }
        }
        if ($registered) { Remove-FoxRegistration $paths.Manifest }
    } catch {
        Restore-FoxFiles $changes $temporary
        throw
    } finally { Remove-FoxTemporaryFiles $temporary }
}

function Assert-FoxOrdinaryUser {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    try {
        $principal = [Security.Principal.WindowsPrincipal]::new($identity)
        if ($principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
            throw 'Run the Fox WebUSB installer as an ordinary user, not in an elevated shell'
        }
    } finally { $identity.Dispose() }
}
