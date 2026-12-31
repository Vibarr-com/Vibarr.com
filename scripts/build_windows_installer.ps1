<#
.SYNOPSIS
  Builds Windows .msi installers (vibarr-<version>-windows-x64.msi and vibarr-<version>-windows-arm64.msi)
  using WiX Toolset (supports both WiX v3 candle.exe/light.exe and WiX v4/v5 wix.exe).
  Optionally Authenticode-signs vibarr.exe and the .msi when WINDOWS_CERT_PFX_BASE64 and
  WINDOWS_CERT_PASSWORD environment variables are set.
#>
[CmdletBinding()]
param(
    [string]$Version = "",
    [string]$OutDir = "dist-release",
    [ValidateSet("all", "x64", "arm64")]
    [string]$Arch = "all",
    [string]$BinaryPath = ""
)

$ErrorActionPreference = "Stop"
Set-StrictMode -Version Latest

$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
if ([string]::IsNullOrWhiteSpace($Version)) {
    $Version = (Get-Content (Join-Path $RepoRoot "version.txt") -Raw).Trim()
}
$Version = $Version.TrimStart("v")
if ($Version -notmatch '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$') {
    throw "Invalid version '$Version' (expected 1.2.3 or 1.2.3-rc.1)"
}

# Windows Installer ProductVersion requires numeric major.minor.build
$MsiVersion = ($Version -split '-')[0]

if (-not [System.IO.Path]::IsPathRooted($OutDir)) {
    $OutDir = Join-Path $RepoRoot $OutDir
}
New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
$OutDir = (Resolve-Path $OutDir).Path

function Find-SignTool {
    $cmd = Get-Command "signtool.exe" -ErrorAction SilentlyContinue
    if ($cmd) { return $cmd.Source }
    $kitsRoot = Join-Path ${env:ProgramFiles(x86)} "Windows Kits\10\bin"
    if (Test-Path $kitsRoot) {
        $found = Get-ChildItem -Path $kitsRoot -Filter "signtool.exe" -Recurse -ErrorAction SilentlyContinue |
            Where-Object { $_.FullName -match '\\x64\\signtool\.exe$' } |
            Sort-Object FullName -Descending |
            Select-Object -First 1
        if ($found) { return $found.FullName }
    }
    throw "signtool.exe not found in PATH or Windows Kits"
}

function Invoke-CodeSign {
    param(
        [string]$FilePath,
        [string]$PfxPath,
        [string]$Password
    )
    $signtool = Find-SignTool
    & $signtool sign /f $PfxPath /p $Password /fd SHA256 /tr "http://timestamp.digicert.com" /td SHA256 $FilePath
    if ($LASTEXITCODE -ne 0) {
        throw "signtool.exe failed for $FilePath (exit code $LASTEXITCODE)"
    }
}

# Detect WiX v3 (candle.exe + light.exe) or WiX v4/v5 (wix.exe)
$WixMode = ""
$CandleExe = ""
$LightExe = ""
$WixExe = ""

$candleCmd = Get-Command "candle.exe" -ErrorAction SilentlyContinue
$lightCmd = Get-Command "light.exe" -ErrorAction SilentlyContinue
if ($candleCmd -and $lightCmd) {
    $WixMode = "v3"
    $CandleExe = $candleCmd.Source
    $LightExe = $lightCmd.Source
} elseif ($env:WIX -and (Test-Path (Join-Path $env:WIX "bin\candle.exe"))) {
    $WixMode = "v3"
    $CandleExe = Join-Path $env:WIX "bin\candle.exe"
    $LightExe = Join-Path $env:WIX "bin\light.exe"
} else {
    $wix3Dir = Get-ChildItem -Path ${env:ProgramFiles(x86)} -Filter "WiX Toolset*" -Directory -ErrorAction SilentlyContinue |
        Sort-Object Name -Descending | Select-Object -First 1
    if ($wix3Dir -and (Test-Path (Join-Path $wix3Dir.FullName "bin\candle.exe"))) {
        $WixMode = "v3"
        $CandleExe = Join-Path $wix3Dir.FullName "bin\candle.exe"
        $LightExe = Join-Path $wix3Dir.FullName "bin\light.exe"
    }
}

if (-not $WixMode) {
    $wixCmd = Get-Command "wix.exe" -ErrorAction SilentlyContinue
    if (-not $wixCmd) {
        $wixCmd = Get-Command "wix" -ErrorAction SilentlyContinue
    }
    if (-not $wixCmd) {
        Write-Host "Installing WiX Toolset CLI via dotnet tool..."
        & dotnet tool install --global wix --version 5.0.2
        if ($LASTEXITCODE -ne 0) {
            throw "Neither pre-installed WiX nor 'dotnet tool install --global wix' succeeded"
        }
        $dotnetTools = Join-Path $HOME ".dotnet\tools"
        $env:PATH = "$dotnetTools;$env:PATH"
        $wixCmd = Get-Command "wix" -ErrorAction Stop
    }
    $WixMode = "v4"
    $WixExe = $wixCmd.Source
}

Write-Host "Using WiX mode: $WixMode"

$WorkRoot = Join-Path ([System.IO.Path]::GetTempPath()) ("vibarr-msi-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Force -Path $WorkRoot | Out-Null

try {
    $PfxPath = ""
    if (-not [string]::IsNullOrWhiteSpace($env:WINDOWS_CERT_PFX_BASE64) -and -not [string]::IsNullOrWhiteSpace($env:WINDOWS_CERT_PASSWORD)) {
        $PfxPath = Join-Path $WorkRoot "codesign.pfx"
        [System.IO.File]::WriteAllBytes($PfxPath, [System.Convert]::FromBase64String($env:WINDOWS_CERT_PFX_BASE64))
        Write-Host "Windows Authenticode signing enabled"
    } else {
        Write-Host "Skipping Authenticode signing (WINDOWS_CERT_PFX_BASE64 / WINDOWS_CERT_PASSWORD not set)"
    }

    $Targets = if ($Arch -eq "all") { @("x64", "arm64") } else { @($Arch) }
    if ($BinaryPath -and $Targets.Count -gt 1) {
        throw "Specify -Arch x64 or -Arch arm64 when passing -BinaryPath"
    }

    foreach ($targetArch in $Targets) {
        $archStage = Join-Path $WorkRoot $targetArch
        $payloadDir = Join-Path $archStage "payload"
        New-Item -ItemType Directory -Force -Path $payloadDir | Out-Null

        if ($BinaryPath) {
            Copy-Item -LiteralPath $BinaryPath -Destination (Join-Path $payloadDir "vibarr.exe") -Force
        } else {
            $zipPath = Join-Path $OutDir "vibarr-$Version-windows-$targetArch.zip"
            if (-not (Test-Path -LiteralPath $zipPath)) {
                throw "Missing portable archive: $zipPath"
            }
            $unpackDir = Join-Path $archStage "unpack"
            Expand-Archive -LiteralPath $zipPath -DestinationPath $unpackDir -Force
            $extractedExe = Join-Path $unpackDir "vibarr-$Version-windows-$targetArch\vibarr.exe"
            if (-not (Test-Path -LiteralPath $extractedExe)) {
                throw "vibarr.exe not found inside $zipPath"
            }
            Copy-Item -LiteralPath $extractedExe -Destination (Join-Path $payloadDir "vibarr.exe") -Force
        }

        Copy-Item -LiteralPath (Join-Path $RepoRoot "LICENSE") -Destination (Join-Path $payloadDir "LICENSE.txt") -Force
        Copy-Item -LiteralPath (Join-Path $RepoRoot "README.md") -Destination (Join-Path $payloadDir "README.md") -Force
        Copy-Item -LiteralPath (Join-Path $RepoRoot "THIRD_PARTY_NOTICES.txt") -Destination (Join-Path $payloadDir "THIRD_PARTY_NOTICES.txt") -Force

        $urlFile = Join-Path $payloadDir "VibarrWebUI.url"
        Set-Content -LiteralPath $urlFile -Encoding ASCII -Value "[InternetShortcut]`r`nURL=http://127.0.0.1:9705/`r`n"

        if ($PfxPath) {
            Invoke-CodeSign -FilePath (Join-Path $payloadDir "vibarr.exe") -PfxPath $PfxPath -Password $env:WINDOWS_CERT_PASSWORD
        }

        $upgradeCode = if ($targetArch -eq "arm64") {
            "D4A8C71E-9705-4B3A-9E6F-2C8B51A49706"
        } else {
            "D4A8C71E-9705-4B3A-9E6F-2C8B51A49705"
        }

        $wxsPath = Join-Path $archStage "vibarr.wxs"
        $outMsi = Join-Path $OutDir "vibarr-$Version-windows-$targetArch.msi"
        if (Test-Path -LiteralPath $outMsi) {
            Remove-Item -LiteralPath $outMsi -Force
        }

        if ($WixMode -eq "v3") {
            $wxs = @"
<?xml version="1.0" encoding="UTF-8"?>
<Wix xmlns="http://schemas.microsoft.com/wix/2006/wi">
  <Product Id="*"
           Name="Vibarr"
           Language="1033"
           Version="$MsiVersion"
           Manufacturer="Vibarr"
           UpgradeCode="$upgradeCode">
    <Package InstallerVersion="500"
             Compressed="yes"
             InstallScope="perMachine"
             Platform="$targetArch"
             Description="Vibarr Self-Hosted Media Automation Platform" />
    <MajorUpgrade AllowSameVersionUpgrades="yes" DowngradeErrorMessage="A newer version of Vibarr is already installed." />
    <MediaTemplate EmbedCab="yes" />

    <Directory Id="TARGETDIR" Name="SourceDir">
      <Directory Id="ProgramFiles64Folder">
        <Directory Id="INSTALLFOLDER" Name="Vibarr">
          <Component Id="CmpVibarrExe" Guid="*" Win64="yes">
            <File Id="FilVibarrExe" Source="$payloadDir\vibarr.exe" KeyPath="yes" />
          </Component>
          <Component Id="CmpLicense" Guid="*" Win64="yes">
            <File Id="FilLicense" Source="$payloadDir\LICENSE.txt" KeyPath="yes" />
          </Component>
          <Component Id="CmpReadme" Guid="*" Win64="yes">
            <File Id="FilReadme" Source="$payloadDir\README.md" KeyPath="yes" />
          </Component>
          <Component Id="CmpNotices" Guid="*" Win64="yes">
            <File Id="FilNotices" Source="$payloadDir\THIRD_PARTY_NOTICES.txt" KeyPath="yes" />
          </Component>
          <Component Id="CmpWebUiUrl" Guid="*" Win64="yes">
            <File Id="FilWebUiUrl" Source="$payloadDir\VibarrWebUI.url" KeyPath="yes" />
          </Component>
        </Directory>
      </Directory>
      <Directory Id="ProgramMenuFolder">
        <Directory Id="VibarrProgramMenuDir" Name="Vibarr">
          <Component Id="CmpStartMenuShortcuts" Guid="*" Win64="yes">
            <Shortcut Id="StartVibarrServerShortcut"
                      Name="Start Vibarr Server"
                      Description="Start the Vibarr media automation server"
                      Target="[INSTALLFOLDER]vibarr.exe"
                      WorkingDirectory="INSTALLFOLDER" />
            <Shortcut Id="OpenVibarrWebUiShortcut"
                      Name="Open Vibarr Web UI"
                      Description="Open Vibarr in your default web browser"
                      Target="[INSTALLFOLDER]VibarrWebUI.url" />
            <RemoveFolder Id="RemoveVibarrProgramMenuDir" Directory="VibarrProgramMenuDir" On="uninstall" />
            <RegistryValue Root="HKCU" Key="Software\Vibarr" Name="StartMenuShortcuts" Type="integer" Value="1" KeyPath="yes" />
          </Component>
        </Directory>
      </Directory>
    </Directory>

    <Feature Id="MainFeature" Title="Vibarr" Level="1">
      <ComponentRef Id="CmpVibarrExe" />
      <ComponentRef Id="CmpLicense" />
      <ComponentRef Id="CmpReadme" />
      <ComponentRef Id="CmpNotices" />
      <ComponentRef Id="CmpWebUiUrl" />
      <ComponentRef Id="CmpStartMenuShortcuts" />
    </Feature>
  </Product>
</Wix>
"@
            Set-Content -LiteralPath $wxsPath -Encoding UTF8 -Value $wxs
            $wixObj = Join-Path $archStage "vibarr.wixobj"
            & $CandleExe -nologo -arch $targetArch -out $wixObj $wxsPath
            if ($LASTEXITCODE -ne 0) { throw "candle.exe failed for $targetArch" }
            # Suppress ICE61/ICE64/ICE38/ICE43 false-positive warnings on per-machine HKCU shortcut keypaths if needed
            & $LightExe -nologo -sval -out $outMsi $wixObj
            if ($LASTEXITCODE -ne 0) { throw "light.exe failed for $targetArch" }
        } else {
            $wxs = @"
<?xml version="1.0" encoding="UTF-8"?>
<Wix xmlns="http://wixtoolset.org/schemas/v4/wxs">
  <Package Name="Vibarr"
           Language="1033"
           Version="$MsiVersion"
           Manufacturer="Vibarr"
           UpgradeCode="$upgradeCode"
           InstallerVersion="500"
           Compressed="yes"
           Scope="perMachine">
    <MajorUpgrade AllowSameVersionUpgrades="yes" DowngradeErrorMessage="A newer version of Vibarr is already installed." />
    <MediaTemplate EmbedCab="yes" />

    <StandardDirectory Id="ProgramFiles64Folder">
      <Directory Id="INSTALLFOLDER" Name="Vibarr">
        <Component Id="CmpVibarrExe" Guid="*">
          <File Id="FilVibarrExe" Source="$payloadDir\vibarr.exe" KeyPath="yes" />
        </Component>
        <Component Id="CmpLicense" Guid="*">
          <File Id="FilLicense" Source="$payloadDir\LICENSE.txt" KeyPath="yes" />
        </Component>
        <Component Id="CmpReadme" Guid="*">
          <File Id="FilReadme" Source="$payloadDir\README.md" KeyPath="yes" />
        </Component>
        <Component Id="CmpNotices" Guid="*">
          <File Id="FilNotices" Source="$payloadDir\THIRD_PARTY_NOTICES.txt" KeyPath="yes" />
        </Component>
        <Component Id="CmpWebUiUrl" Guid="*">
          <File Id="FilWebUiUrl" Source="$payloadDir\VibarrWebUI.url" KeyPath="yes" />
        </Component>
      </Directory>
    </StandardDirectory>

    <StandardDirectory Id="ProgramMenuFolder">
      <Directory Id="VibarrProgramMenuDir" Name="Vibarr">
        <Component Id="CmpStartMenuShortcuts" Guid="*">
          <Shortcut Id="StartVibarrServerShortcut"
                    Name="Start Vibarr Server"
                    Description="Start the Vibarr media automation server"
                    Target="[INSTALLFOLDER]vibarr.exe"
                    WorkingDirectory="INSTALLFOLDER" />
          <Shortcut Id="OpenVibarrWebUiShortcut"
                    Name="Open Vibarr Web UI"
                    Description="Open Vibarr in your default web browser"
                    Target="[INSTALLFOLDER]VibarrWebUI.url" />
          <RemoveFolder Id="RemoveVibarrProgramMenuDir" Directory="VibarrProgramMenuDir" On="uninstall" />
          <RegistryValue Root="HKCU" Key="Software\Vibarr" Name="StartMenuShortcuts" Type="integer" Value="1" KeyPath="yes" />
        </Component>
      </Directory>
    </StandardDirectory>

    <Feature Id="MainFeature" Title="Vibarr" Level="1">
      <ComponentRef Id="CmpVibarrExe" />
      <ComponentRef Id="CmpLicense" />
      <ComponentRef Id="CmpReadme" />
      <ComponentRef Id="CmpNotices" />
      <ComponentRef Id="CmpWebUiUrl" />
      <ComponentRef Id="CmpStartMenuShortcuts" />
    </Feature>
  </Package>
</Wix>
"@
            Set-Content -LiteralPath $wxsPath -Encoding UTF8 -Value $wxs
            & $WixExe build -arch $targetArch -o $outMsi $wxsPath
            if ($LASTEXITCODE -ne 0) { throw "wix build failed for $targetArch" }
        }

        if (-not (Test-Path -LiteralPath $outMsi)) {
            throw "MSI was not created: $outMsi"
        }

        if ($PfxPath) {
            Invoke-CodeSign -FilePath $outMsi -PfxPath $PfxPath -Password $env:WINDOWS_CERT_PASSWORD
        }

        $size = (Get-Item -LiteralPath $outMsi).Length
        Write-Host ("Built {0} ({1} bytes)" -f (Split-Path -Leaf $outMsi), $size)
    }
} finally {
    Remove-Item -LiteralPath $WorkRoot -Recurse -Force -ErrorAction SilentlyContinue
}
