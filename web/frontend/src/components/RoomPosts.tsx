import { useCallback, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { ArrowDown, Loader2, MessageSquare, Send, Trash2 } from "lucide-react";
import { toast } from "sonner";
import { ChatGroup, chatBubbleClass } from "@/components/ChatGroup";
import { LoadErrorAlert } from "@/components/LoadErrorAlert";
import { MessageText } from "@/components/MessageText";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Skeleton } from "@/components/ui/skeleton";
import { Textarea } from "@/components/ui/textarea";
import type { RoomPosts as RoomPostsState } from "@/hooks/useRoomPosts";
import { truncateMid } from "@/lib/format";
import { MAX_POST_BYTES, byteLength, roomsApi, type RoomPost } from "@/lib/roomsApi";
import { cn } from "@/lib/utils";

const BOTTOM_SLACK_PX = 80;
const GROUP_GAP_MS = 5 * 60 * 1000;

interface PostGroup {
  author: string;
  own: boolean;
  posts: RoomPost[];
}

function groupPosts(posts: RoomPost[]): PostGroup[] {
  const out: PostGroup[] = [];
  for (const p of posts) {
    const last = out[out.length - 1];
    const prev = last?.posts[last.posts.length - 1];
    if (
      last &&
      last.author === p.author &&
      Math.abs(Date.parse(p.receivedAt) - Date.parse(prev.receivedAt)) < GROUP_GAP_MS
    ) {
      last.posts.push(p);
    } else {
      out.push({ author: p.author, own: p.own, posts: [p] });
    }
  }
  return out;
}

export function RoomPosts({
  roomId,
  roomName,
  running,
  state,
  draft,
  onDraft,
}: {
  roomId: number;
  roomName: string;
  running: boolean;
  state: RoomPostsState;
  draft: string;
  onDraft: (v: string) => void;
}) {
  const { posts, error, hasOlder, loadingOlder, olderError, reload, loadOlder, add, drop } = state;
  const scrollRef = useRef<HTMLDivElement>(null);
  const seen = useRef<{ first: number; last: number; height: number } | null>(null);
  const atBottom = useRef(true);
  const [unread, setUnread] = useState(0);
  const [asking, setAsking] = useState<RoomPost | null>(null);

  const groups = useMemo(() => groupPosts(posts ?? []), [posts]);

  useLayoutEffect(() => {
    const el = scrollRef.current;
    if (!el || !posts || posts.length === 0) return;
    const now = { first: posts[0].id, last: posts[posts.length - 1].id, height: el.scrollHeight };
    const before = seen.current;
    seen.current = now;
    if (!before) {
      el.scrollTop = el.scrollHeight;
      return;
    }
    if (now.first < before.first) el.scrollTop += now.height - before.height;
    if (now.last > before.last) {
      if (atBottom.current || posts[posts.length - 1].own) {
        el.scrollTo({ top: el.scrollHeight, behavior: "smooth" });
      } else {
        const fresh = posts.filter((p) => p.id > before.last).length;
        setUnread((n) => n + fresh);
      }
    }
  }, [posts]);

  const onScroll = () => {
    const el = scrollRef.current;
    if (!el) return;
    atBottom.current = el.scrollHeight - el.scrollTop - el.clientHeight <= BOTTOM_SLACK_PX;
    if (seen.current) seen.current.height = el.scrollHeight;
    if (atBottom.current) setUnread(0);
    // A failed page waits for its button, or resting at the top would retry it forever.
    if (el.scrollTop <= 80 && hasOlder && !olderError) loadOlder();
  };

  return (
    <section className="panel flex min-h-0 flex-1 flex-col" aria-label="Posts">
      <div className="relative flex min-h-0 flex-1 flex-col">
        <div
          ref={scrollRef}
          onScroll={onScroll}
          tabIndex={0}
          role="log"
          aria-label={`Posts in ${roomName}`}
          className="flex flex-1 flex-col justify-end-safe space-y-4 overflow-x-hidden overflow-y-auto bg-background/30 px-3 py-4 [overflow-anchor:none] sm:px-4"
        >
          {posts === null ? (
            error ? (
              <LoadErrorAlert message={error} onRetry={reload} />
            ) : (
              <>
                <Skeleton className="h-12 w-3/5 rounded-sm" />
                <Skeleton className="ml-auto h-12 w-1/2 rounded-sm" />
                <Skeleton className="h-12 w-2/5 rounded-sm" />
              </>
            )
          ) : posts.length === 0 ? (
            <div className="flex h-full flex-col items-center justify-center gap-3 text-center text-muted-foreground">
              <MessageSquare className="size-8 opacity-50" strokeWidth={1.2} />
              <span className="font-mono text-xs uppercase tracking-[0.12em]">No posts yet</span>
              <span className="max-w-xs text-sm">
                Members' posts show up here.{running ? " You can write the first one below." : ""}
              </span>
            </div>
          ) : (
            <>
              {hasOlder ? (
                <div className="flex justify-center">
                  <Button
                    variant="ghost"
                    size="sm"
                    onClick={loadOlder}
                    disabled={loadingOlder}
                    className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground"
                  >
                    {loadingOlder ? <Loader2 className="size-3 animate-spin" /> : null}
                    {olderError ? "couldn't load older posts · retry" : "older posts"}
                  </Button>
                </div>
              ) : null}
              {groups.map((g) => (
                <ChatGroup
                  key={g.posts[0].id}
                  own={g.own}
                  avatarName={g.own ? roomName : g.posts[0].authorName || g.author.slice(0, 12)}
                  label={g.own ? roomName : g.posts[0].authorName || truncateMid(g.author, 8, 4)}
                  receivedAt={g.posts[0].receivedAt}
                >
                  {g.posts.map((p) => (
                    <PostBubble key={p.id} post={p} roomName={roomName} onDelete={setAsking} />
                  ))}
                </ChatGroup>
              ))}
            </>
          )}
        </div>
        {unread > 0 ? (
          <button
            type="button"
            onClick={() => {
              setUnread(0);
              scrollRef.current?.scrollTo({ top: scrollRef.current.scrollHeight, behavior: "smooth" });
            }}
            className="absolute inset-x-0 bottom-3 mx-auto flex w-fit items-center gap-1.5 rounded-sm border border-primary/40 bg-card px-3 py-1.5 font-mono text-[10px] uppercase tracking-[0.12em] text-primary transition-colors hover:bg-primary/10"
          >
            <ArrowDown className="size-3" />
            <span className="tabular-nums">{unread}</span>
            {unread === 1 ? "new post" : "new posts"}
          </button>
        ) : null}
      </div>

      {posts !== null && error ? <LoadErrorAlert message={error} onRetry={reload} /> : null}

      <Composer roomId={roomId} running={running} draft={draft} onDraft={onDraft} onPosted={add} />

      {asking ? (
        <DeletePostDialog
          roomId={roomId}
          post={asking}
          onClose={() => setAsking(null)}
          onDeleted={() => {
            drop(asking.id);
            setAsking(null);
          }}
        />
      ) : null}
    </section>
  );
}

function PostBubble({
  post,
  roomName,
  onDelete,
}: {
  post: RoomPost;
  roomName: string;
  onDelete: (p: RoomPost) => void;
}) {
  const [tapped, setTapped] = useState(false);
  return (
    <div
      className={cn("group/msg flex max-w-full items-center gap-1.5", post.own ? "flex-row-reverse" : "flex-row")}
    >
      <div onClick={() => setTapped((v) => !v)} className={cn(chatBubbleClass(post.own), "min-w-0")}>
        <MessageText text={post.text} ownName={roomName} ownPubkey={post.own ? post.author : null} />
      </div>
      <button
        type="button"
        onClick={() => onDelete(post)}
        aria-label={`Delete post: ${post.text.slice(0, 40)}`}
        className={cn(
          "grid size-8 shrink-0 place-items-center rounded-sm border border-transparent text-muted-foreground/70 transition-opacity hover:border-border hover:bg-muted/60 hover:text-destructive",
          // Hidden must also mean untappable: opacity alone still took the tap.
          tapped
            ? "opacity-100"
            : "pointer-events-none opacity-0 group-hover/msg:pointer-events-auto group-hover/msg:opacity-100 focus-visible:pointer-events-auto focus-visible:opacity-100",
        )}
      >
        <Trash2 className="size-3.5" strokeWidth={1.6} />
      </button>
    </div>
  );
}

function Composer({
  roomId,
  running,
  draft,
  onDraft,
  onPosted,
}: {
  roomId: number;
  running: boolean;
  draft: string;
  onDraft: (v: string) => void;
  onPosted: (p: RoomPost) => void;
}) {
  const [sending, setSending] = useState(false);
  const inputRef = useRef<HTMLTextAreaElement>(null);
  const text = draft.trim();
  const bytes = byteLength(text);
  const over = bytes > MAX_POST_BYTES;

  const send = useCallback(async () => {
    if (sending || text === "" || over || !running) return;
    setSending(true);
    try {
      onPosted(await roomsApi.post(roomId, text));
      onDraft("");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "The post was not sent");
    } finally {
      setSending(false);
      inputRef.current?.focus();
    }
  }, [sending, text, over, running, roomId, onPosted, onDraft]);

  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key !== "Enter" || e.shiftKey || e.nativeEvent.isComposing) return;
    e.preventDefault();
    void send();
  };

  return (
    <div className="border-t border-border bg-card">
      <div className="flex items-end gap-2 px-3 py-2">
        <Textarea
          ref={inputRef}
          rows={1}
          value={draft}
          onChange={(e) => onDraft(e.target.value)}
          onKeyDown={onKey}
          readOnly={sending}
          disabled={!running}
          aria-label="Post as the room"
          aria-describedby="room-composer-hint"
          aria-invalid={over || undefined}
          placeholder={running ? "post as the room…" : "the room isn't running"}
          className="max-h-25 min-h-10 min-w-0 flex-1 resize-none rounded-none border-border bg-background font-mono text-base leading-6 md:text-sm"
        />
        <Button
          onClick={() => void send()}
          aria-label="Send post"
          disabled={sending || text === "" || over || !running}
          size="icon"
          className="size-10.5 rounded-none"
        >
          {sending ? <Loader2 className="size-5 animate-spin" /> : <Send className="size-6" />}
        </Button>
      </div>
      <div
        id="room-composer-hint"
        className="flex items-center justify-between gap-3 px-3 pb-2 font-mono text-[10px] text-muted-foreground"
      >
        <span>
          Members see it as the room's own post<span className="hidden sm:inline"> · Enter sends · Shift+Enter new line</span>
        </span>
        <span className={cn("shrink-0 tabular-nums", over && "font-semibold text-destructive")}>
          {bytes}/{MAX_POST_BYTES} bytes
        </span>
      </div>
    </div>
  );
}

function DeletePostDialog({
  roomId,
  post,
  onClose,
  onDeleted,
}: {
  roomId: number;
  post: RoomPost;
  onClose: () => void;
  onDeleted: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const remove = async () => {
    setBusy(true);
    try {
      await roomsApi.deletePost(roomId, post.id);
      toast.success("Post deleted");
      onDeleted();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Failed to delete the post");
      setBusy(false);
    }
  };
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="rounded-none sm:max-w-md">
        <DialogHeader>
          <DialogTitle className="font-mono text-sm uppercase tracking-widest">Delete this post?</DialogTitle>
          <DialogDescription>
            It goes from this node, and members who haven't got it yet won't. Members who already have the post keep
            it.
          </DialogDescription>
        </DialogHeader>
        <p className="max-h-40 overflow-y-auto border border-border bg-background/30 px-3 py-2 text-sm whitespace-pre-wrap wrap-anywhere">
          {post.text}
        </p>
        <DialogFooter>
          <Button
            variant="ghost"
            size="sm"
            onClick={onClose}
            className="rounded-none font-mono text-[11px] uppercase tracking-[0.12em]"
          >
            cancel
          </Button>
          <Button
            variant="destructive"
            size="sm"
            onClick={() => void remove()}
            disabled={busy}
            className="rounded-none font-mono text-[11px] uppercase tracking-[0.12em]"
          >
            {busy ? <Loader2 className="size-3.5 animate-spin" /> : <Trash2 className="size-3.5" />}
            delete post
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
