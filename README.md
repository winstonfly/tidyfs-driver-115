# tidyfs-driver-115

Official Go reference **TSP v1** storage driver plugin for [tidyfs](https://github.com/winstonfly/tidyfs), connecting 115 Cloud with terminal QR-code login.

## Features

- **115 App QR-Code Login (`login`)**: Scan a compact terminal QR code with the official 115 mobile App (`--app mac` by default; also supports `linux`, `alipaymini`, `wechatmini`, `tv`, `web`); saves session with `0600` permissions to `~/.tidyfs/115-session.json` and automatically persists rotated `Set-Cookie` headers.
- **Zero-friction Auth Priority**: OpenAPI Bearer Token → Explicit Cookie → Saved QR Session.
- **Built-in Token-Bucket Rate Limiter & Backoff**: Protects your 115 account from rate-limit triggers.
- **ID-based (`fid`/`cid`) Semantics & `batch_move`**.
- **Offline Mock Mode (`mock_root`)**: Passes `tidyfs driver test` 7/7 offline.

## Quick Start

```bash
# 1. Build single Go binary
go build -o tidyfs-driver-115 ./cmd/tidyfs-driver-115

# 2. Scan QR code with your 115 mobile App
./tidyfs-driver-115 login

# 3. Verify saved session
./tidyfs-driver-115 status
```

## Configure in `~/.tidyfs/config.yaml`

```yaml
remotes:
  my115:
    driver: /path/to/tidyfs-driver-115
    config:
      root_cid: "0"   # Replace with a test folder CID first
      qps: 1.5
```

Then manage 115 directly through `tidyfs`:

```bash
tidyfs my115:                                  # Claude-style interactive TUI
tidyfs watch my115: --pack media --interval 60 # Background low-frequency auto-organizer
tidyfs find 流浪地球                            # 0-API, 1ms local fuzzy search
```
