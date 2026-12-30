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
Copy-Item "$root\assets\social-preview.png" "$public\assets\social-preview.png" -Force
Copy-Item "$root\assets\screenshots\*.png" "$public\assets\screenshots\" -Force
Copy-Item "$root\assets\screenshots\*.webp" "$public\assets\screenshots\" -Force

if ($NoDeploy) {
    Write-Host "[i] Built site/public/ locally (deploy skipped)."
    return
}

& "$root\admin\node_modules\.bin\wrangler.cmd" deploy --config "$PSScriptRoot\wrangler.toml"
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
