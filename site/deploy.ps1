param([switch]$NoDeploy)

# Build site/public/ from the repo-root landing page, site pages and shared
# assets, then deploy to Cloudflare Workers Static Assets (custom domain
# studio.ianlab.net.eu.org), mirroring admin's deploy:web. Wrangler comes from
# admin/node_modules. Pass -NoDeploy to build site/public/ locally without
# publishing.
$ErrorActionPreference = "Stop"
$root = Split-Path $PSScriptRoot -Parent
$public = Join-Path $PSScriptRoot "public"

if (Test-Path -LiteralPath $public) {
    Remove-Item -LiteralPath $public -Recurse -Force
}
New-Item -ItemType Directory -Force -Path "$public\assets\screenshots" | Out-Null
Copy-Item "$root\index.html" "$public\index.html" -Force
Copy-Item "$PSScriptRoot\robots.txt" "$public\robots.txt" -Force
Copy-Item "$PSScriptRoot\_redirects" "$public\_redirects" -Force
Copy-Item "$PSScriptRoot\_headers" "$public\_headers" -Force
Copy-Item "$PSScriptRoot\sitemap.xml" "$public\sitemap.xml" -Force
Copy-Item "$root\assets\site.css" "$public\assets\site.css" -Force
Copy-Item "$root\assets\listings" "$public\assets\listings" -Recurse -Force
Copy-Item "$PSScriptRoot\pages\*" "$public\" -Recurse -Force
Copy-Item "$root\assets\live-recorder-studio-logo.svg" "$public\assets\live-recorder-studio-logo.svg" -Force
Copy-Item "$root\assets\live-recorder-studio-logo.png" "$public\assets\live-recorder-studio-logo.png" -Force
Copy-Item "$root\assets\claude.svg", "$root\assets\opencode.svg" "$public\assets\" -Force
Copy-Item "$root\assets\social-preview.png" "$public\assets\social-preview.png" -Force
Copy-Item "$root\assets\screenshots\*.png" "$public\assets\screenshots\" -Force
Copy-Item "$root\assets\screenshots\*.webp" "$public\assets\screenshots\" -Force

# /demo/ is the app's own web/ UI with demo.js standing in for the local server.
# Streaming libraries are dropped: without them the UI plays the clips directly.
& node "$PSScriptRoot\demo\check.mjs"
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
$demo = Join-Path $public "demo"
New-Item -ItemType Directory -Force -Path $demo | Out-Null
Copy-Item "$PSScriptRoot\demo\clips" "$demo\clips" -Recurse
Copy-Item "$PSScriptRoot\demo\demo.js", "$PSScriptRoot\demo\phone.html", "$root\web\glass.js", "$root\web\favicon.svg", "$root\web\banner.png" $demo
$utf8 = New-Object Text.UTF8Encoding $false
$version = (Get-Content "$root\mygo.json" -Raw | ConvertFrom-Json).version
foreach ($name in "app.js", "styles.css", "glass.css", "mica.css", "mobile.css", "mobile.js", "index.html") {
    $text = [IO.File]::ReadAllText("$root\web\$name")
    $text = [regex]::Replace($text, '(["''(])/(favicon\.svg|banner\.png|styles\.css|glass\.css|mica\.css|mobile\.css|mobile\.js|glass\.js|app\.js)', '$1/demo/$2')
    if ($name -eq "index.html") {
        $banner = [IO.File]::ReadAllText("$PSScriptRoot\demo\banner.html")
        $text = [regex]::Replace($text, '<script src="/vendor/[^"]+"></script>\s*', '')
        $text = $text.Replace('<script src="/demo/app.js">', "<script>window.DEMO_VERSION = `"$version`";</script>`n<script src=`"/demo/demo.js`"></script>`n<script src=`"/demo/app.js`">")
        $text = $text.Replace('<div class="content">', "<div class=`"content`">`n$banner")
        # Phones, in either orientation, get a short page instead (checked after the viewport tag, which sets the width). site.css hides the link with the same query.
        $text = [regex]::Replace($text, '(<meta name="viewport"[^>]*>)', "`$1`n<script>if (matchMedia(`"(pointer:coarse) and (max-width:599px),(pointer:coarse) and (max-height:599px)`").matches) { location.replace(`"/demo/phone.html`"); }</script>")
        $text = $text.Replace('</head>', "<meta name=`"robots`" content=`"noindex`">`n</head>")
        if (-not ($text.Contains("demo.js") -and $text.Contains("demoBanner") -and $text.Contains("noindex") -and $text.Contains("phone.html"))) { throw "web/index.html changed; update the demo build above." }
    }
    [IO.File]::WriteAllText("$demo\$name", $text, $utf8)
}

if ($NoDeploy) {
    Write-Host "[i] Built site/public/ locally (deploy skipped)."
    return
}

& "$root\admin\node_modules\.bin\wrangler.cmd" deploy --config "$PSScriptRoot\wrangler.toml"
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
