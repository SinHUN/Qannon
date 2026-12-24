# Development and technical notes

Qannon builds and ships as a single container. The Dockerfile pins the Go and Node.js builder images by digest, installs frontend packages from the lockfile, type-checks and bundles the frontend, and runs the Go tests. The `scratch` image contains the Qannon binary, bundled web assets, the system CA bundle, and the initial state file. See [deployment instructions](deployment.md).

## Runtime measurements and local API

Process CPU usage is calculated from user and kernel CPU time across samples. A value of 100% represents one logical CPU. Resident memory in Linux is an approximate reading from `/proc/self/statm`. **System** separately reports memory usage, local memory limits, and local CPU quotas from the applicable Linux cgroups. Those limits describe the matched group and can be constrained by ancestors. The collector supports cgroup v1, v2, and hybrid setups and omits unavailable readings. [Linux cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html) · [Linux cgroup v1 memory controller](https://docs.kernel.org/admin-guide/cgroup-v1/memory.html)

The browser reads both local snapshots with `GET /api/v1/overview`. `GET /api/v1/runtime` and `GET /api/v1/network` expose them individually. Snapshot reads stay local. `GET /healthz` checks the Qannon server independently of the QAN RPC. Docker runs the Qannon binary in health-check mode to make a bounded request to this endpoint over the container's loopback interface.

The UI and API share an origin. The server bounds headers and request URIs, rejects request bodies, applies read and write deadlines, and sets a restrictive Content Security Policy. The runtime serves bundled assets locally. Its external requests are the read-only TestNet observations.

## TestNet sampling

Qannon runs one shared observation at startup with a 60-second deadline. It verifies the Chain ID with `eth_chainId` and reuses the verified ID for the lifetime of the process. It waits one second after verification before reading the first head. The second head read starts 24 seconds after the first completes. If the two reads provide an interval, Qannon can request one node label. Otherwise, a valid head allows a lookup of its exact parent by hash. Both optional calls require available budget and start at least one second after the second head read. A normal round uses four requests at startup and three after chain verification. Chain ID and block reads have an eight-second timeout. Node label reads have a three-second timeout. The fixed HTTPS endpoint uses certificate verification and rejects redirects. Responses are limited to 1 MiB. [QAN TestNet API methods](https://docs.qanplatform.com/testnet/qan-api-methods)

Qannon keeps the last verified parent in memory across observations. When the current head identifies that parent by hash and height, Qannon calculates the interval locally, even if the request budget is exhausted. A cache miss requires an RPC lookup.

**Refresh** starts a round through the same-origin `POST /api/v1/network/refresh` endpoint. A request received during an observation joins the existing round. A refresh during a monitoring read shares that attempt as its first sample. The next scheduled monitoring read waits at least 45 seconds after the observation finishes. The browser disables **Refresh** and **Start monitoring** until the observation finishes. An attempt to enable monitoring during an active observation returns HTTP 409.

**Start monitoring** enables a shared mode that reads only the latest block about every 45 seconds after chain verification. Continuous block requests have a 12-second timeout. The progress bar counts down to the next scheduled network sample and includes delays from backoff, the shared request budget, and upstream cooldowns. Monitoring stays active even if all browser tabs close. **Stop monitoring** ends the schedule. Continuous monitoring starts disabled. Averages use distinct, validated blocks within the 60-second measurement window. A parent-based estimate is marked as a single interval. When the average cannot be refreshed, monitoring can retain the previous figure and label it **Last measured**. The UI shows block age at sampling time for a one-shot observation and relative to the current time during monitoring. Failed samples preserve the last valid block and its original timestamp. Sample times display in UTC.

A lower head with a newer timestamp is kept as a candidate. The next regular sample can confirm it by showing a higher block and later timestamp within 60 seconds. Adjacent blocks must also agree on the parent hash. The existing head stays visible until then. This recovery uses the regular schedule.

Both modes share a rolling cap of five outbound requests per minute per Qannon instance. A blocked refresh returns HTTP 429 with `Retry-After` and a JSON `reason` of `local_budget` or `rpc_cooldown`. HTTP 429 and 503, JSON-RPC rate limits, and JSON-RPC errors −32005 (limit exceeded) and −32002 (resource unavailable) stop the round and pause both modes. Repeated upstream limits or unavailability increase the pause from 60 to 90 and then 180 seconds. A longer `Retry-After` takes precedence. A successful round clears the escalation. Continuous reads also back off to 90 and then 180 seconds on repeated timeouts. Calls use single-request JSON-RPC because the public endpoint rejected a two-method batch.

RPC response time covers reading the response body and decoding the JSON-RPC payload. Each new call clears the preceding HTTP status and latency. The UI uses the same field for transport failures, HTTP errors, and JSON-RPC errors. **Observed RPC nodes** lists the labels returned by `web3_clientVersion` during one-shot observations with **First Seen** and **Last Seen**. The list grows as Qannon encounters new responders through the public endpoint. Native runs save the labels to `.local/state` unless `QANNON_STATE_DIR` is set.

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

On 2026-12-24 the Go tests and vet passed on Windows amd64. The frontend build and both dependency audits passed. Docker Desktop built the Linux amd64 image and passed the isolated smoke test with all nine browser tests in Edge. The RPC tests used a local HTTPS server. The public TestNet and NAS deployment were outside this check.

```powershell
go test -count=1 ./...
docker build --platform linux/amd64 --tag qannon:rpc-check .
$env:QANNON_BROWSER_CHANNEL = 'msedge'
powershell -NoProfile -File scripts/smoke.ps1 -Image qannon:rpc-check -Browser
```
