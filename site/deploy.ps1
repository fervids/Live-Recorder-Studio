# Refresh site/public/ from the repo-root site files, then deploy to
# Cloudflare Workers Static Assets (custom domain studio.ianlab.net.eu.org),
# mirroring admin's deploy:web. Wrangler comes from admin/node_modules.
$ErrorActionPreference = "Stop"
$root = Split-Path $PSScriptRoot -Parent

New-Item -ItemType Directory -Force -Path "$PSScriptRoot\public\assets" | Out-Null
New-Item -ItemType Directory -Force -Path "$PSScriptRoot\public\assets\screenshots" | Out-Null
Copy-Item "$root\index.html" "$PSScriptRoot\public\index.html" -Force
Copy-Item "$PSScriptRoot\robots.txt" "$PSScriptRoot\public\robots.txt" -Force
Copy-Item "$PSScriptRoot\sitemap.xml" "$PSScriptRoot\public\sitemap.xml" -Force
Copy-Item "$root\assets\live-recorder-studio-logo.svg" "$PSScriptRoot\public\assets\live-recorder-studio-logo.svg" -Force
Copy-Item "$root\assets\live-recorder-studio-logo.png" "$PSScriptRoot\public\assets\live-recorder-studio-logo.png" -Force
Copy-Item "$root\assets\screenshots\01-studio.png" "$PSScriptRoot\public\assets\screenshots\01-studio.png" -Force

& "$root\admin\node_modules\.bin\wrangler.cmd" deploy --config "$PSScriptRoot\wrangler.toml"
