# tidyfs-driver-115

Official Go reference **TSP v1** storage driver plugin for [tidyfs](https://github.com/winstonfly/tidyfs), connecting 115 Cloud OpenAPI with zero third-party dependencies.

## Features

- **Zero-dependency single Go binary** communicating over `TSP v1` (JSON-RPC 2.0 over stdio)
- **Built-in token-bucket rate limiter & exponential backoff** for 115 anti-risk safety
- **ID-based (`fid`/`cid`) semantics**, `fs.batch_move` coalescing, and `fs.rapid_upload` (SHA1 + 128KB)
- **Offline ID-based mock mode** (`mock_root`) for instant `tidyfs driver test` verification

## Build

```bash
go build -o tidyfs-driver-115 ./cmd/tidyfs-driver-115
```

## Configure in `~/.tidyfs/config.yaml`

```yaml
remotes:
  my115:
    driver: /path/to/tidyfs-driver-115
    config:
      token: "${TIDYFS_115_TOKEN}"
      root_cid: "0"
      qps: 1.5
```

Then manage 115 directly through `tidyfs`:

```bash
tidyfs my115:                              # Claude-style interactive TUI
tidyfs watch my115: --pack media --interval 60
tidyfs sync /local/movies my115: --organize media
tidyfs find 流浪地球
```

## Verify with `tidyfs driver test`

```bash
tidyfs driver test "./tidyfs-driver-115" --config '{"mock_root":"/tmp/115-mock"}'
```
