import { useState } from "react";
import { api } from "../api";
import { Logo, messageOf } from "../ui";

export function LoginScreen({ onLogin }: { onLogin: () => void }) {
  const [token, setToken] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    setBusy(true);
    setError("");
    try {
      await api.login(token.trim());
      onLogin();
    } catch (err) {
      setError(messageOf(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="mx-auto flex min-h-screen w-full max-w-[400px] flex-col justify-center px-5 py-10">
      <Logo size={64} />
      <h1 className="mt-6 font-display text-4xl leading-none font-extrabold tracking-[-0.03em]">Studio admin</h1>
      <p className="mt-3 text-ink-muted">See who is using Live Recorder Studio, what is failing and what people are saying.</p>
      <form onSubmit={submit} className="mt-8">
        <label className="font-semibold" htmlFor="token">Admin token</label>
        <input
          id="token"
          type="password"
          autoComplete="current-password"
          autoFocus
          value={token}
          onChange={(e) => setToken(e.target.value)}
          aria-invalid={Boolean(error)}
          aria-describedby={error ? "token-error" : "token-hint"}
          className="field mt-2 min-h-12"
        />
        {error ? (
          <p id="token-error" role="alert" className="mt-2 text-bad">{error}</p>
        ) : (
          <p id="token-hint" className="mt-2 text-sm text-ink-muted">The ADMIN_TOKEN secret set on the Worker.</p>
        )}
        <button type="submit" disabled={busy || !token.trim()} className="btn btn-primary mt-5 min-h-12 w-full text-base">
          {busy ? "Signing in…" : "Sign in"}
        </button>
      </form>
    </main>
  );
}
