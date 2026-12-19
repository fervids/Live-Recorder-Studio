# Refresh site/public/ from the repo-root site files, then deploy to
# Cloudflare Workers Static Assets (custom domain studio.ianlab.net.eu.org),
# mirroring admin's deploy:web. Wrangler comes from admin/node_modules.
$ErrorActionPreference = "Stop"
$root = Split-Path $PSScriptRoot -Parent

New-Item -ItemType Directory -Force -Path "$PSScriptRoot\public\assets" | Out-Null
Copy-Item "$root\index.html" "$PSScriptRoot\public\index.html" -Force
Copy-Item "$root\assets\live-recorder-studio-logo.svg" "$PSScriptRoot\public\assets\live-recorder-studio-logo.svg" -Force

& "$root\admin\node_modules\.bin\wrangler.cmd" deploy --config "$PSScriptRoot\wrangler.toml"
