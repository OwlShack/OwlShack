import { useCallback, useEffect, useRef, useState } from "react";
import { roomsApi, type RoomPost } from "@/lib/roomsApi";

const PAGE = 50;

export interface RoomPosts {
  /** Oldest first, by row id; null until the first page loads. */
  posts: RoomPost[] | null;
  error: string | null;
  hasOlder: boolean;
  loadingOlder: boolean;
  olderError: boolean;
  reload: () => void;
  loadOlder: () => void;
  add: (p: RoomPost) => void;
  drop: (id: number) => void;
}

const EMPTY: { posts: RoomPost[] | null; hasOlder: boolean } = { posts: null, hasOlder: false };

const byId = (a: RoomPost, b: RoomPost) => a.id - b.id;

export function useRoomPosts(roomId: number | null): RoomPosts {
  const [{ posts, hasOlder }, setHeld] = useState(EMPTY);
  const [error, setError] = useState<string | null>(null);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const [olderError, setOlderError] = useState(false);
  const seq = useRef(0);
  const olderBusy = useRef(false);
  // What the socket said while a page was on its way, which that page may not know.
  const arrived = useRef(new Set<number>());
  const deleted = useRef(new Set<number>());

  const reload = useCallback(async () => {
    if (roomId === null) return;
    const id = ++seq.current;
    olderBusy.current = false;
    setLoadingOlder(false);
    setOlderError(false);
    setError(null);
    arrived.current.clear();
    try {
      const page = (await roomsApi.posts(roomId, PAGE)).sort(byId);
      if (seq.current !== id) return;
      const oldest = page.length > 0 ? page[0].id : Infinity;
      const full = page.length === PAGE;
      setHeld((held) => {
        const ids = new Set(page.map((p) => p.id));
        const all = held.posts ?? [];
        // Older pages stay only when they join up with this one; a gap would look like a quiet spell.
        const joined = full && all.some((p) => ids.has(p.id));
        const extra = all.filter(
          (p) => !ids.has(p.id) && (arrived.current.has(p.id) || (joined && p.id < oldest)),
        );
        return {
          posts: [...extra, ...page].filter((p) => !deleted.current.has(p.id)).sort(byId),
          hasOlder: full && (held.hasOlder || !extra.some((p) => p.id < oldest)),
        };
      });
    } catch (e) {
      if (seq.current === id) setError(e instanceof Error ? e.message : "Failed to load posts");
    }
  }, [roomId]);

  useEffect(() => {
    setHeld(EMPTY);
    deleted.current.clear();
    void reload();
    return () => {
      seq.current++;
    };
  }, [reload]);

  const oldestId = posts?.[0]?.id;
  const loadOlder = useCallback(async () => {
    if (roomId === null || oldestId === undefined || olderBusy.current) return;
    olderBusy.current = true;
    const id = seq.current;
    setLoadingOlder(true);
    setOlderError(false);
    try {
      const page = await roomsApi.posts(roomId, PAGE, oldestId);
      if (seq.current !== id) return;
      setHeld((held) => {
        const all = held.posts ?? [];
        const ids = new Set(all.map((p) => p.id));
        return {
          posts: [...page.filter((p) => !ids.has(p.id) && !deleted.current.has(p.id)), ...all].sort(byId),
          hasOlder: page.length === PAGE,
        };
      });
    } catch {
      if (seq.current === id) setOlderError(true);
    } finally {
      if (seq.current === id) {
        olderBusy.current = false;
        setLoadingOlder(false);
      }
    }
  }, [roomId, oldestId]);

  const add = useCallback((p: RoomPost) => {
    arrived.current.add(p.id);
    setHeld((held) => {
      const all = held.posts ?? [];
      return all.some((x) => x.id === p.id) ? held : { ...held, posts: [...all, p].sort(byId) };
    });
  }, []);
  const drop = useCallback((id: number) => {
    deleted.current.add(id);
    setHeld((held) => ({ ...held, posts: held.posts?.filter((p) => p.id !== id) ?? null }));
  }, []);

  return { posts, error, hasOlder, loadingOlder, olderError, reload, loadOlder, add, drop };
}
