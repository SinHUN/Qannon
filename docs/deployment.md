# Deploy Qannon

## Build and run on Docker Desktop

Use Docker with its Linux engine and Compose v2. From the repository root, build the image and start it.

```powershell
docker build --platform linux/amd64 --tag qannon:0.1.0 .
docker compose up --detach --wait
```

Open [Qannon on localhost](http://127.0.0.1:8080). Use `docker compose down` to remove the deployment while keeping its named data volume. For an image built elsewhere, import it into the target Docker engine and run the same Compose command from the directory containing `compose.yaml`. The build machine needs the source checkout. The target needs the image and the Compose file.

## Configure access

Qannon serves HTTP and the monitoring views are available without signing in. Keep the port on loopback or restrict it to a trusted administration network. Docker Engine versions before 28.0.0 have a documented limitation on loopback-only publication on the local network. [Docker port publishing](https://docs.docker.com/engine/network/port-publishing/)

| Variable | Default | Purpose |
| --- | --- | --- |
| `QANNON_IMAGE` | `qannon:0.1.0` | Tag of the image present in the target Docker engine. |
| `QANNON_BIND_IP` | `127.0.0.1` | Docker host address for publishing the HTTP port. On a NAS, use its trusted LAN address if you need remote access. |
| `QANNON_PORT` | `8080` | Published port on the Docker host. |
| `QANNON_ALLOWED_HOST` | Empty | Optional hostname without a port, such as `qannon.example.internal`. Literal IP addresses and `localhost` are already accepted. |
| `QANNON_NETWORK_ENABLED` | `true` | Set to `false` to disable TestNet requests and hide Network Overview. |

Compose runs Qannon as a non-root user with a read-only root filesystem, all Linux capabilities dropped, and privilege escalation disabled. The `qannon-state` volume holds the locally observed RPC node labels and their first and last seen times. It persists across restarts and container replacement.

## Deploy an image through Portainer

This procedure targets Portainer with a Docker Standalone environment. Qannon's Portainer deployment still needs verification.

1. On the build machine, export the image with `docker image save --output qannon-0.1.0.tar qannon:0.1.0`.
2. In the target environment, open **Images**, choose **Import**, and select the archive. Confirm that the imported tag is `qannon:0.1.0`. [Portainer image import](https://docs.portainer.io/user/docker/images/import)
3. Open **Stacks**, choose **Add stack**, and upload `compose.yaml`. Set the published address as described above, then deploy. The stack uses the imported image directly. [Portainer stack deployment](https://docs.portainer.io/user/docker/stacks/add)
4. Confirm the container is healthy and open the published address. Check **Overview**, **System**, and **Settings**. If you set container resource limits, compare them with **System**.

## Enable Qannon container controls

The lifecycle Compose override adds **Restart** and **Stop** for the Qannon container under **Settings**. Keep the port on loopback and open Qannon through `127.0.0.1` or `localhost`. Each command requires the deployment's control token.

From the repository root, generate a token once in the ignored local environment file and start the deployment with both Compose files.

```powershell
New-Item -ItemType Directory -Force .local | Out-Null
if (!(Test-Path -LiteralPath .local/qannon-control.env)) {
    $qannonTokenBytes = New-Object byte[] 32
    $qannonTokenRandom = [Security.Cryptography.RandomNumberGenerator]::Create()
    try { $qannonTokenRandom.GetBytes($qannonTokenBytes) } finally { $qannonTokenRandom.Dispose() }
    $qannonTokenHex = ([BitConverter]::ToString($qannonTokenBytes) -replace '-', '').ToLowerInvariant()
    Set-Content -LiteralPath .local/qannon-control.env -Encoding ASCII -Value "QANNON_CONTROL_TOKEN=$qannonTokenHex"
}
docker compose --env-file .local/qannon-control.env -f compose.yaml -f compose.lifecycle.yaml up --detach --wait
```

Paste the value after `QANNON_CONTROL_TOKEN=` into the action dialog. **Restart** becomes available after ten seconds. The browser sends the token in an authorization header for the action. The override uses Docker's `on-failure` policy. A restart request exits with code 75, which triggers a restart. A stop request exits with code 0. Start the stopped container from Docker Desktop. The policy leaves it stopped across a Docker daemon restart. [Docker restart policies](https://docs.docker.com/engine/containers/start-containers-automatically/)

Both controls act on Qannon's own process through Docker's exit handling and use the standard container permissions. The lifecycle override still needs verification in Portainer.
