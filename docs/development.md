# Development and technical notes

Qannon builds and ships as a single container. The Dockerfile pins the Go and Node.js builder images by digest, installs frontend packages from the lockfile, type-checks and bundles the frontend, and runs the Go tests. The `scratch` image contains the Qannon binary, bundled web assets, the system CA bundle, and the initial state file. See [deployment instructions](deployment.md).

## Runtime measurements and local API

Process CPU usage is calculated from user and kernel CPU time across samples. A value of 100% represents one logical CPU. Resident memory in Linux is an approximate reading from `/proc/self/statm`. **System** separately reports memory usage, local memory limits, and local CPU quotas from the applicable Linux cgroups. Those limits describe the matched group and can be constrained by ancestors. The collector supports cgroup v1, v2, and hybrid setups and omits unavailable readings. [Linux cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html) · [Linux cgroup v1 memory controller](https://docs.kernel.org/admin-guide/cgroup-v1/memory.html)

The browser reads both local snapshots with `GET /api/v1/overview`. `GET /api/v1/runtime` and `GET /api/v1/network` expose them individually. Snapshot reads stay local. `GET /healthz` checks the Qannon server independently of the QAN RPC. Docker runs the Qannon binary in health-check mode to make a bounded request to this endpoint over the container's loopback interface.

The UI and API share an origin. The server bounds headers and request URIs, rejects request bodies, applies read and write deadlines, and sets a restrictive Content Security Policy. The runtime serves bundled assets locally. Its external requests are the read-only TestNet observations.

## TestNet sampling

Qannon checks the public TestNet RPC once at startup with `web3_clientVersion`. **Start monitoring** repeats that request about every 45 seconds with a 12-second timeout. Monitoring continues after all tabs close. **Stop monitoring** ends the schedule. Continuous monitoring starts disabled. The countdown includes shared request budget delays and upstream cooldowns.

Monitoring schedules a block check at most once every ten minutes. After a successful node check, Qannon can use the midpoint of the 45-second interval for one additional call. It reserves a request for the next node check and skips the extra call if the budget is tight or the interval is too short. The first available slot verifies `eth_chainId`. Qannon retains the verified ID for the lifetime of the process. The next eligible slot reads the latest block with `eth_getBlockByNumber` and `["latest", false]`. Both calls have an eight-second timeout. Stopping monitoring cancels the scheduled check.

The header **Refresh** reads local snapshots. API clients can still request a block using `POST /api/v1/network/refresh`. Concurrent requests share one check. A request during a node check waits for that request to finish. The fixed HTTPS endpoint uses certificate verification and rejects redirects. Responses are limited to 1 MiB. [QAN TestNet API methods](https://docs.qanplatform.com/testnet/qan-api-methods)

Qannon calculates average block time from the difference in timestamps divided by the change in height between successive, validated samples. Both sample times and block timestamps must be within 60 seconds of each other. The regular ten-minute schedule leaves the average hidden unless a separate block request provides a comparable sample. When a new interval is unavailable, the UI retains the previous average with **Last measured** and its UTC timestamp.

The UI shows the last successful sample in UTC and the elapsed time since that sample. Block age is relative to the last successful block check. A failed head read preserves the previous block and displays the error, including after monitoring stops. A warning also appears when three consecutive successful head reads return the same height. A new height or a failed read resets that sequence. These indicators use the existing samples.

A lower head with a newer timestamp is kept as a candidate. The next block check can confirm it by showing a higher block and later timestamp within 60 seconds. Adjacent blocks must also agree on the parent hash. The existing head stays visible until then. The UI warns about older blocks only after two consecutive reads return a lower height.

Both modes share a rolling cap of five outbound requests per minute per Qannon instance. A blocked refresh returns HTTP 429 with `Retry-After` and a JSON `reason` of `local_budget` or `rpc_cooldown`. Timeouts, transport failures, HTTP 429 and server errors, JSON-RPC rate limits, and JSON-RPC errors −32005 (limit exceeded) and −32002 (resource unavailable) stop the round and pause both modes. Repeated failures increase the pause from 60 to 120 and then 240 seconds. A longer `Retry-After` takes precedence. A successful node or block check clears the escalation. Calls use single-request JSON-RPC because the public endpoint rejected a two-method batch.

**Node RPC response time** measures the responder check. **Block RPC response time** measures the latest block request. Each covers reading and decoding the response. The network snapshot exposes separate `nodeRpc`, `chainRpc`, and `rpc` readings. Their `timing` records the last observed phase, elapsed time, DNS, TCP and TLS durations when available, and time to the first response byte. Reused connections can omit setup timings. Timeouts log the method, phase and elapsed milliseconds locally. No extra requests are required.

**Observed RPC nodes** lists responders identified by `web3_clientVersion` with **First Seen** and **Last Seen**. A label identifies the responder to that request alone. Native runs save the labels to `.local/state` unless `QANNON_STATE_DIR` is set.

## Checks

Use Go 1.27.5 and Node.js 24 to match the builders. Run the following from the source checkout.

```powershell
go test ./...
go vet ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

Push-Location web
npm ci
npm run typecheck
npm run audit
npm run build
Pop-Location
```

Go tests drive the sampler against a controlled HTTPS JSON-RPC server. The Go and npm audits consult their public advisory databases. After building the Docker image, run the isolated smoke test.

```powershell
powershell -NoProfile -File scripts/smoke.ps1
```

The smoke test checks health, runtime and cgroup readings, container permissions, UI routes, and the JavaScript bundle with external observations disabled. For browser tests, install Chromium with `npx playwright install chromium` from `web`, then add `-Browser` to the smoke command. To use an installed Edge browser, set `$env:QANNON_BROWSER_CHANNEL = 'msedge'`. Use `-Lifecycle` to also execute the isolated browser-driven restart and stop test.

After building the frontend, you can serve it locally with `go run ./cmd/qannon` from the repository root. Native Windows runs provide Go runtime readings. Run in Docker to see Linux process and cgroup readings.

### RPC sampling verification

On 2026-12-24 the Go tests and vet passed on Windows amd64. The frontend build and both dependency audits passed. Docker Desktop built the Linux amd64 image and passed the isolated smoke test with all ten browser tests in Edge. The RPC tests used a local HTTPS server. The isolated smoke test disabled public TestNet requests. NAS deployment was outside this check.

```powershell
go test -count=1 ./...
docker build --platform linux/amd64 --tag qannon:rpc-check .
$env:QANNON_BROWSER_CHANNEL = 'msedge'
powershell -NoProfile -File scripts/smoke.ps1 -Image qannon:rpc-check -Browser
```
