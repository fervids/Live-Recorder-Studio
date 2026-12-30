import { useRef, useState } from "react";
import { ApiError, api } from "../api";
import { fmtDateTime, fmtInt, fmtRelative } from "../format";
import type { FeedbackItem } from "../types";
import { Banner, EmptyState, PageHead, messageOf } from "../ui";

const CATEGORY: Record<FeedbackItem["category"], { label: string; cls: string }> = {
  bug: { label: "Bug", cls: "badge-bad" },
  idea: { label: "Idea", cls: "badge-info" },
  question: { label: "Question", cls: "badge-warn" },
  other: { label: "Other", cls: "badge-neutral" },
};

export function FeedbackView({ items, error, refreshing, onRefresh, onReplied, onSignedOut }: {
  items: FeedbackItem[];
  error: string;
  refreshing: boolean;
  onRefresh: () => void;
  onReplied: (id: number, at: number) => void;
  onSignedOut: () => void;
}) {
  const [filter, setFilter] = useState<"waiting" | "all">("waiting");
  const [replyingTo, setReplyingTo] = useState<number | null>(null);
  const [draft, setDraft] = useState("");
  const [replyError, setReplyError] = useState("");
  const [sending, setSending] = useState(false);
  const [sentFor, setSentFor] = useState<number | null>(null);
  const busyRef = useRef(false);
  const waiting = items.filter((i) => i.reply_count === 0).length;
  // Keep the message just answered in view so the confirmation can be read.
  const shown = filter === "all" ? items : items.filter((i) => i.reply_count === 0 || i.id === sentFor);

  function close() {
    setReplyingTo(null);
    setDraft("");
    setReplyError("");
  }

  async function send(id: number) {
    if (!draft.trim() || busyRef.current) return;
    busyRef.current = true;
    setSending(true);
    setReplyError("");
    setSentFor(null);
    try {
      const r = await api.replyToFeedback(id, draft);
      onReplied(id, r.reply?.created_at ?? Math.floor(Date.now() / 1000));
      close();
      setSentFor(id);
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) onSignedOut();
      else setReplyError(messageOf(err));
    } finally {
      busyRef.current = false;
      setSending(false);
    }
  }

  return (
    <div className="max-w-[820px]">
      <PageHead
        title="Feedback"
        lead="Messages sent from the app. Your reply appears inside their app."
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <div className="seg" role="group" aria-label="Which messages to show">
              <button type="button" className="seg-btn" aria-pressed={filter === "waiting"} onClick={() => setFilter("waiting")}>Waiting <span className="num">{fmtInt(waiting)}</span></button>
              <button type="button" className="seg-btn" aria-pressed={filter === "all"} onClick={() => setFilter("all")}>All <span className="num">{fmtInt(items.length)}</span></button>
            </div>
            <button type="button" onClick={onRefresh} disabled={refreshing} className="btn">{refreshing ? "Checking…" : "Check for new"}</button>
          </div>
        }
      />
      {error && <Banner kind="error" action="Try again" onAction={onRefresh}>Couldn't load feedback. {error}</Banner>}
      {shown.length ? (
        <ul className="grid gap-4">
          {shown.map((item) => {
            const cat = CATEGORY[item.category] ?? CATEGORY.other;
            const open = replyingTo === item.id;
            return (
              <li key={item.id} className="panel p-6">
                <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-ink-muted">
                  <span className={`badge ${cat.cls}`}>{cat.label}</span>
                  <time title={fmtDateTime(item.created_at)}>{fmtRelative(item.created_at)}</time>
                  <span>v{item.app_version ?? "?"}</span>
                  <span className="font-mono">{item.install_short}</span>
                </div>
                <p className="mt-3 max-w-[68ch] text-[17px] leading-relaxed break-words whitespace-pre-wrap">{item.message}</p>
                {open ? (
                  <form className="mt-5" onSubmit={(e) => { e.preventDefault(); void send(item.id); }}>
                    <label htmlFor={`reply-${item.id}`} className="font-semibold">Your reply</label>
                    <textarea
                      id={`reply-${item.id}`}
                      value={draft}
                      onChange={(e) => { setDraft(e.target.value); if (replyError) setReplyError(""); }}
                      onKeyDown={(e) => {
                        if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
                          e.preventDefault();
                          void send(item.id);
                        }
                      }}
                      maxLength={1000}
                      rows={4}
                      autoFocus
                      disabled={sending}
                      className="field mt-2 resize-y leading-relaxed disabled:opacity-60"
                    />
                    {replyError && <p role="alert" className="mt-1 text-bad">{replyError}</p>}
                    <div className="mt-3 flex flex-wrap items-center gap-2">
                      <button type="submit" disabled={sending || !draft.trim()} className="btn btn-primary">{sending ? "Sending…" : "Send reply"}</button>
                      <button type="button" onClick={close} disabled={sending} className="btn">Cancel</button>
                      <span className="num ml-auto text-sm text-ink-muted">{fmtInt(draft.length)} / 1,000</span>
                    </div>
                  </form>
                ) : (
                  <div className="mt-4 flex flex-wrap items-center gap-x-4 gap-y-2">
                    <button type="button" className="btn" onClick={() => { close(); setSentFor(null); setReplyingTo(item.id); }}>
                      {item.reply_count ? "Reply again" : "Reply"}
                    </button>
                    {sentFor === item.id ? (
                      <span role="status" className="text-good">Reply sent. They'll see it in the app.</span>
                    ) : item.reply_count > 0 && (
                      <span className="text-sm text-ink-muted" title={fmtDateTime(item.last_reply_at)}>
                        {item.reply_count === 1 ? "Replied" : `Replied ${fmtInt(item.reply_count)} times, last`} {fmtRelative(item.last_reply_at)}
                      </span>
                    )}
                  </div>
                )}
              </li>
            );
          })}
        </ul>
      ) : !error && (
        <div className="panel">
          {items.length
            ? <EmptyState title="You're all caught up" hint="Every message has a reply. Choose All to read them again." />
            : <EmptyState title="No feedback yet" hint="Messages people send from the app appear here." />}
        </div>
      )}
    </div>
  );
}
