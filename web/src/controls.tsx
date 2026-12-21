import { useRef, useState } from "react";
import type { FormEvent } from "react";

export type ContainerAction = "restart" | "stop";

export function ContainerControls({
  restartReady,
  onAccepted,
}: {
  restartReady: boolean;
  onAccepted: (action: ContainerAction) => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [action, setAction] = useState<ContainerAction | null>(null);
  const [token, setToken] = useState("");
  const [notice, setNotice] = useState("");
  const [pending, setPending] = useState(false);

  function open(next: ContainerAction) {
    setAction(next);
    dialog.current?.showModal();
  }

  function reset() {
    setAction(null);
    setToken("");
    setNotice("");
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!action || pending) return;
    setPending(true);
    setNotice("");
    setToken("");
    try {
      const response = await fetch(`/api/v1/container/${action}`, {
        method: "POST",
        mode: "same-origin",
        headers: { Authorization: `Bearer ${token}` },
        signal: AbortSignal.timeout(5000),
      });
      if (response.status === 202) {
        dialog.current?.close();
        onAccepted(action);
      } else if (response.status === 403) {
        setNotice("Control token or request origin rejected.");
      } else if (response.status === 409) {
        setNotice("The container is starting or an action is already in progress.");
      } else {
        setNotice("The container action was rejected.");
      }
    } catch {
      setNotice("Could not confirm the container action.");
    } finally {
      setPending(false);
    }
  }

  const label = action === "stop" ? "Stop" : "Restart";
  return (
    <div className="container-controls">
      <button type="button" onClick={() => open("restart")} disabled={!restartReady}
        title={restartReady ? undefined : "Available after 10 seconds of uptime"}>Restart</button>
      <button type="button" onClick={() => open("stop")}>Stop</button>
      <dialog ref={dialog} onClose={reset} onCancel={(event) => { if (pending) event.preventDefault(); }}
        aria-labelledby="control-title">
        <form onSubmit={submit}>
          <h2 id="control-title">{label} Qannon container</h2>
          {action === "stop" && <p>Start the container from Docker to reopen Qannon.</p>}
          <label htmlFor="control-token">Control token</label>
          <input id="control-token" type="password" autoComplete="off" autoFocus required
            pattern="[0-9a-fA-F]{64}" maxLength={64} value={token} disabled={pending}
            onChange={(event) => setToken(event.target.value)} />
          {notice && <p role="alert">{notice}</p>}
          <div className="dialog-actions">
            <button type="button" onClick={() => dialog.current?.close()} disabled={pending}>Cancel</button>
            <button type="submit" disabled={pending}>{label}</button>
          </div>
        </form>
      </dialog>
    </div>
  );
}
