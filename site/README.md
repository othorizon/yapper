# Yapper landing page

[yapper.easyagentteam.dev](https://yapper.easyagentteam.dev) is a static site. This directory contains
the source, brand assets, tests and lockfile. It can be copied and built on its own.

## Develop

Run all commands from this directory with Node.js 22.12+ and Corepack.

```sh
corepack pnpm install --frozen-lockfile
corepack pnpm dev
```

`corepack pnpm build` checks types and writes a self-contained `dist/index.html`.
Open that file directly to review the Chinese version. Append `?lang=en` for English.

## Test locally

```sh
corepack pnpm exec playwright install chromium
corepack pnpm test:e2e
```

If Chromium is already installed, set `CHROMIUM_PATH` to its executable and skip the browser install.

## Publish manually

Use Wrangler 4 with the Cloudflare account that manages `easyagentteam.dev`. Sign in with
`wrangler login` if needed. If you have multiple accounts, set `CLOUDFLARE_ACCOUNT_ID` in your shell.

```sh
corepack pnpm build && wrangler deploy
```

[wrangler.toml](wrangler.toml) publishes only `dist/` to the `yapper-landing` Worker.
Use `wrangler deploy --dry-run` after building to check the package locally.
Pushing or merging changes never publishes the site.
