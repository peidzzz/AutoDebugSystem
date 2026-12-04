# 编译 SerialMateX 上位机：先构建 frontend/dist，再用 go build 出单文件 exe。
# 产物名带版本号：build\bin\SerialMateX-<Version>.exe（Version 取自 main.go 的 const Version）。
#
# 用法（在仓库任意位置）：
#   powershell -NoProfile -ExecutionPolicy Bypass -File SerialMateX\build.ps1
#   powershell -NoProfile -ExecutionPolicy Bypass -File SerialMateX\build.ps1 -SkipFrontend
#
# 说明：
# * 本机没有 wails CLI 也可用：图标 / 清单 / 版本资源来自已提交的 SerialMateX-res.syso；
#   Go 1.27 下 `wails build` 会报 "internal error: package bytes without types was imported"，
#   所以这里直接用 go build — 但必须带 wails build 自己用的那两个标签，
#   否则编出来的是个假 exe：弹框「Wails applications will not build without the correct build tags」。
#   这里照抄 wails v2 生产构建的参数：
#     -tags desktop,production  +  -ldflags "-w -s -H windowsgui"（-H windowsgui 免开控制台窗口）
# * 前端构建的临时目录改到 build\tmp：esbuild 在 %TEMP% 里清理临时文件时可能被系统拦下
#   （Access is denied），放到仓库内更稳。
param(
  [switch]$SkipFrontend
)

$ErrorActionPreference = "Stop"
$pkg = Split-Path -Parent $PSCommandPath
Push-Location $pkg
try {
  # 版本号唯一来源：main.go 的 const Version
  $mainGo = Get-Content (Join-Path $pkg "main.go") -Raw
  if ($mainGo -notmatch 'const\s+Version\s*=\s*"([^"]+)"') {
    throw "main.go 里找不到 const Version"
  }
  $version = $Matches[1]

  # 版本资源（图标 / 清单 / FileVersion）跟着 main.go 走：先重建 syso，避免只改 main.go 时文件属性落后
  # tools\gensyso 是独立 module，必须进它自己的目录跑
  Write-Host "== go run . (tools/gensyso)" -ForegroundColor Cyan
  Push-Location (Join-Path $pkg "tools\gensyso")
  try {
    go run .
    if ($LASTEXITCODE -ne 0) { throw "gensyso 失败" }
  } finally { Pop-Location }

  if (-not $SkipFrontend) {
    $tmp = Join-Path $pkg "build\tmp"
    New-Item -ItemType Directory -Force -Path $tmp | Out-Null
    $env:TEMP = (Resolve-Path $tmp).Path
    $env:TMP = $env:TEMP

    Push-Location (Join-Path $pkg "frontend")
    try {
      Write-Host "== npm run build (frontend)" -ForegroundColor Cyan
      npm run build
      if ($LASTEXITCODE -ne 0) { throw "前端构建失败" }
    } finally { Pop-Location }
  }

  $outDir = Join-Path $pkg "build\bin"
  New-Item -ItemType Directory -Force -Path $outDir | Out-Null
  $exe = Join-Path $outDir ("SerialMateX-{0}.exe" -f $version)

  Write-Host ("== go build -> {0}" -f $exe) -ForegroundColor Cyan
  go build -tags 'desktop,production' -trimpath -ldflags '-w -s -H windowsgui' -o $exe .
  if ($LASTEXITCODE -ne 0) { throw "go build 失败" }

  Write-Host ("OK  {0} ({1:N1} MB)" -f $exe, ((Get-Item $exe).Length / 1MB)) -ForegroundColor Green
} finally {
  Pop-Location
}