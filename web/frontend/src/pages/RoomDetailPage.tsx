import { useCallback, useEffect, useState } from "react";
import {
  AlertTriangle,
  Battery,
  Clock,
  Copy,
  Loader2,
  MessageSquare,
  Send,
  Settings as SettingsIcon,
  Shield,
  Signal,
  Users,
  Wifi,
} from "lucide-react";
import { useNavigate, useParams } from "react-router-dom";
import { toast } from "sonner";
import { BackLink } from "@/components/BackLink";
import { HeaderButton } from "@/components/HeaderButton";
import { InlineConfirm } from "@/components/InlineConfirm";
import { LoadErrorAlert } from "@/components/LoadErrorAlert";
import { ClearStatsButton, Empty, RefreshButton, TabToolbar } from "@/components/NodeUI";
import { PageHeader } from "@/components/PageHeader";
import { PeerAvatar } from "@/components/PeerAvatar";
import {
  PERM_ADMIN,
  PERM_READ_ONLY,
  PERM_READ_WRITE,
  PERM_ROLE_MASK,
  RepeaterTab,
  RepeaterTabsList,
  StatTile,
  roleLabel,
  rolePillClass,
} from "@/components/RepeaterUI";
import { RoomPosts } from "@/components/RoomPosts";
import { RoomSettings } from "@/components/RoomSettings";
import { RoomStatePill } from "@/components/RoomUI";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent } from "@/components/ui/tabs";
import { useApiList } from "@/hooks/useApiList";
import { useRoomPosts } from "@/hooks/useRoomPosts";
import { useWebSocket } from "@/hooks/useWebSocket";
import { formatBattery, formatSecsAgo, formatUptime, timeAgo, truncateMid } from "@/lib/format";
import { useResume } from "@/lib/resume";
import {
  MAX_UNSYNCED,
  roomsApi,
  type ConfigRoom,
  type RoomEvent,
  type RoomMember,
  type RoomStatus,
} from "@/lib/roomsApi";
import { cn } from "@/lib/utils";

type TabKey = "posts" | "members" | "status" | "settings";

export function RoomDetailPage() {
  const { id } = useParams();
  return <RoomDetail key={id} id={Number(id)} />;
}

function RoomDetail({ id }: { id: number }) {
  const navigate = useNavigate();
  const {
    items: rooms,
    setItems: setRooms,
    error,
    reload,
    refresh: refreshRooms,
  } = useApiList<ConfigRoom>("/api/config/rooms", "Failed to load the room");
  const room = rooms?.find((r) => r.id === id);
  const {
    items: statuses,
    error: statusError,
    loading: statusLoading,
    reload: reloadStatus,
    refresh: refreshStatus,
  } = useApiList<RoomStatus>("/api/rooms", "Failed to load the room's status");
  const status = statuses?.find((s) => s.id === id);
  const members = useApiList<RoomMember>(room ? `/api/rooms/${id}/members` : null, "Failed to load members");
  const { refresh: refreshMembers } = members;
  const posts = useRoomPosts(room ? id : null);
  const { add: addPost, drop: dropPost, reload: reloadPosts } = posts;

  const [tab, setTab] = useState<TabKey>("posts");
  const [draft, setDraft] = useState("");
  const [advertising, setAdvertising] = useState(false);

  // All of it is this node's own data, so polling sends nothing over the radio.
  useEffect(() => {
    const timer = setInterval(() => {
      refreshStatus();
      if (tab === "members") refreshMembers();
    }, 5000);
    return () => clearInterval(timer);
  }, [tab, refreshStatus, refreshMembers]);

  const onWs = useCallback(
    (topic: string, data: unknown) => {
      if (topic !== "rooms" || !data) return;
      const ev = data as RoomEvent;
      if (ev.roomId !== id) return;
      if (ev.action === "post") {
        const { action: _, ...post } = ev;
        addPost(post);
      } else if (ev.action === "postDeleted") {
        dropPost(ev.id);
      }
      refreshMembers();
      refreshStatus();
    },
    [id, addPost, dropPost, refreshMembers, refreshStatus],
  );
  useWebSocket(["rooms"], onWs);
  useResume(() => {
    refreshRooms();
    refreshStatus();
    refreshMembers();
    reloadPosts();
  });

  const onSaved = useCallback(
    (saved: ConfigRoom) => {
      setRooms((all) => all?.map((r) => (r.id === saved.id ? saved : r)) ?? null);
      refreshStatus();
      // Keeping fewer posts deletes some.
      reloadPosts();
    },
    [setRooms, refreshStatus, reloadPosts],
  );

  const advertise = async (mode: "flood" | "zero-hop") => {
    setAdvertising(true);
    try {
      await roomsApi.advert(id, mode);
      toast.success(mode === "flood" ? "Flood advert sent" : "Zero-hop advert sent");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Failed to advertise");
    } finally {
      setAdvertising(false);
    }
  };

  const running = status?.running ?? false;

  return (
    <div
      className={cn(
        "flex flex-col gap-4",
        room &&
          tab === "posts" &&
          "h-[calc(100dvh-var(--app-header)-var(--bottom-nav)-3rem)] min-h-128",
      )}
    >
      <BackLink to="/rooms" label="Rooms" />
      <PageHeader
        className="mb-0"
        title="Hosted room"
        actions={
          room ? (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <HeaderButton icon={Send} busy={advertising} disabled={!running || advertising}>
                  advertise
                </HeaderButton>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="rounded-sm">
                <DropdownMenuItem
                  onClick={() => void advertise("flood")}
                  className="font-mono text-xs uppercase tracking-[0.08em]"
                >
                  Flood advert
                </DropdownMenuItem>
                <DropdownMenuItem
                  onClick={() => void advertise("zero-hop")}
                  className="font-mono text-xs uppercase tracking-[0.08em]"
                >
                  Zero-hop / direct
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          ) : undefined
        }
      />

      {error ? <LoadErrorAlert message={error} onRetry={reload} /> : null}
      {!room ? (
        rooms ? (
          <div className="panel">
            <Empty text="this room no longer exists" />
          </div>
        ) : error ? null : (
          <Skeleton className="h-64 w-full rounded-none" />
        )
      ) : (
        <>
          <RoomIdentity room={room} status={status} />
          {status && !status.running ? (
            <div
              role="status"
              className="flex items-start gap-2 border border-warning/40 bg-warning/5 px-3 py-2 font-mono text-[11px] text-warning"
            >
              <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
              <span className="min-w-0 wrap-anywhere">
                This room isn't running{status.problem ? ` (${status.problem})` : ""}, so nobody can join or post.
              </span>
            </div>
          ) : null}

          <Tabs
            value={tab}
            onValueChange={(v) => setTab(v as TabKey)}
            className={cn("gap-4", tab === "posts" && "min-h-0 flex-1")}
          >
            <RepeaterTabsList>
              <RepeaterTab value="posts" icon={<MessageSquare className="size-3" />}>
                Posts
              </RepeaterTab>
              <RepeaterTab value="members" icon={<Users className="size-3" />}>
                Members
              </RepeaterTab>
              <RepeaterTab value="status" icon={<Signal className="size-3" />}>
                Status
              </RepeaterTab>
              <RepeaterTab value="settings" icon={<SettingsIcon className="size-3" />}>
                Settings
              </RepeaterTab>
            </RepeaterTabsList>
            <TabsContent value="posts" className="mt-0 flex min-h-0 flex-col">
              <RoomPosts
                roomId={id}
                roomName={room.name}
                running={running}
                state={posts}
                draft={draft}
                onDraft={setDraft}
              />
            </TabsContent>
            <TabsContent value="members" className="mt-0">
              <MembersTab
                roomId={id}
                members={members.items}
                error={members.error}
                loading={members.loading}
                onReload={members.reload}
                onChanged={members.refresh}
              />
            </TabsContent>
            <TabsContent value="status" className="mt-0">
              <StatusTab
                status={status}
                error={statusError}
                refreshing={statusLoading}
                onRefresh={reloadStatus}
              />
            </TabsContent>
            <TabsContent value="settings" className="mt-0">
              <RoomSettings
                room={room}
                posts={status?.posts}
                onSaved={onSaved}
                onDeleted={() => navigate("/rooms", { replace: true })}
              />
            </TabsContent>
          </Tabs>
        </>
      )}
    </div>
  );
}

function RoomIdentity({ room, status }: { room: ConfigRoom; status: RoomStatus | undefined }) {
  return (
    <section className="panel flex items-center gap-3 p-3 sm:gap-4 sm:p-4">
      <PeerAvatar name={room.name} size="lg" />
      <div className="min-w-0 flex-1 space-y-1">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <span className="min-w-0 max-w-full truncate font-mono text-base font-semibold" title={room.name}>
            {room.name}
          </span>
          <RoomStatePill status={status} />
          {room.guestPasswordSet ? null : (
            <span
              className="border border-warning/40 bg-warning/5 px-1.5 py-0.5 font-mono text-[10px] uppercase tracking-[0.08em] text-warning"
              title="No room password: anyone in range can join and post"
            >
              open to anyone
            </span>
          )}
        </div>
        <code className="block truncate font-mono text-xs text-muted-foreground" title={room.pubkey}>
          {truncateMid(room.pubkey, 10, 8)}
        </code>
      </div>
      <Button
        variant="outline"
        size="sm"
        onClick={async () => {
          try {
            await navigator.clipboard.writeText(room.pubkey);
            toast.success("Public key copied");
          } catch {
            toast.error("Couldn't copy; the full key is in Settings");
          }
        }}
        aria-label="Copy public key"
        className="shrink-0 rounded-none font-mono text-[10px] uppercase tracking-[0.12em]"
      >
        <Copy className="size-3" /> copy
      </Button>
    </section>
  );
}

function deliveryText(m: RoomMember): string {
  const n = m.unsynced >= MAX_UNSYNCED ? `${MAX_UNSYNCED} or more posts` : m.unsynced === 1 ? "1 post" : `${m.unsynced} posts`;
  switch (m.delivery) {
    case "upToDate":
      return "Has every post";
    case "waiting":
      return `${n} on the way`;
    case "notHeard":
      return m.unsynced > 0
        ? `Not heard since the room started · ${n} waiting until they are`
        : "Not heard since the room started";
    case "stopped":
      return `Stopped answering · ${n} waiting until they are heard again`;
  }
}

const DELIVERY_TONE: Record<RoomMember["delivery"], string> = {
  upToDate: "text-success",
  waiting: "text-info",
  notHeard: "text-muted-foreground",
  stopped: "text-warning",
};

// Read only is left out: the firmware lets that role post, and only a guest can't.
const MEMBER_ROLES = [PERM_READ_WRITE, PERM_ADMIN];

function MembersTab({
  roomId,
  members,
  error,
  loading,
  onReload,
  onChanged,
}: {
  roomId: number;
  members: RoomMember[] | null;
  error: string | null;
  loading: boolean;
  onReload: () => void;
  onChanged: () => void;
}) {
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [confirming, setConfirming] = useState<string | null>(null);

  const run = async (m: RoomMember, fn: () => Promise<unknown>, ok: string) => {
    setBusyKey(m.pubkey);
    try {
      await fn();
      toast.success(ok);
      onChanged();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Failed");
    } finally {
      setBusyKey(null);
      setConfirming(null);
    }
  };

  const now = Math.floor(Date.now() / 1000);
  return (
    <div className="space-y-3">
      <TabToolbar label="members" count={members?.length}>
        <RefreshButton spinning={loading} onClick={onReload} />
      </TabToolbar>
      {error ? <LoadErrorAlert message={error} onRetry={onReload} /> : null}
      {members ? (
        <div className="panel divide-y divide-border">
          {members.length === 0 ? (
            <Empty text="nobody has joined yet" />
          ) : (
            members.map((m) => {
              const role = m.permission & PERM_ROLE_MASK;
              const who = m.name || truncateMid(m.pubkey, 8, 4);
              return (
                <div key={m.pubkey} className="flex flex-wrap items-center gap-x-3 gap-y-2 px-3 py-3 sm:px-4">
                  <PeerAvatar name={m.name || m.pubkey.slice(0, 12)} size="sm" />
                  <div className="min-w-0 flex-1 basis-52 space-y-1">
                    <div className="flex items-center gap-2">
                      <span className="min-w-0 truncate font-mono text-sm" title={m.name || m.pubkey}>
                        {who}
                      </span>
                      <span
                        className={cn(
                          "inline-flex shrink-0 items-center gap-1 border px-1.5 py-0.5 font-mono text-[9px] uppercase tracking-[0.12em]",
                          rolePillClass(m.permission),
                        )}
                      >
                        <Shield className="size-2.5" />
                        {roleLabel(m.permission)}
                      </span>
                    </div>
                    <p className={cn("font-mono text-[11px]", DELIVERY_TONE[m.delivery])}>{deliveryText(m)}</p>
                    <p className="font-mono text-[10px] text-muted-foreground">
                      {m.lastSeen > 0 ? `seen ${formatSecsAgo(Math.max(0, now - m.lastSeen))}` : "never seen"}
                      {m.saved ? "" : " · forgotten when the room restarts"}
                    </p>
                  </div>
                  <div className="ml-auto flex items-center gap-2">
                    <Select
                      value={String(role)}
                      onValueChange={(v) => {
                        const perm = Number(v);
                        void run(
                          m,
                          () => roomsApi.setMember(roomId, m.pubkey, perm),
                          `${who} is now ${roleLabel(perm)}`,
                        );
                      }}
                      disabled={busyKey !== null}
                    >
                      <SelectTrigger
                        aria-label={`Role of ${who}`}
                        className="h-9 w-36 rounded-none border-border bg-background font-mono text-[10px] uppercase tracking-widest"
                      >
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent className="rounded-none font-mono text-xs">
                        {MEMBER_ROLES.includes(role) ? null : (
                          <SelectItem value={String(role)} disabled className="rounded-none font-mono text-xs">
                            {roleLabel(role)}
                          </SelectItem>
                        )}
                        {MEMBER_ROLES.map((r) => (
                          <SelectItem key={r} value={String(r)} className="rounded-none font-mono text-xs">
                            {roleLabel(r)}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                    {busyKey === m.pubkey ? (
                      <Loader2 className="size-3.5 animate-spin text-muted-foreground" />
                    ) : (
                      <InlineConfirm
                        confirming={confirming === m.pubkey}
                        onAskRemove={() => setConfirming(m.pubkey)}
                        onCancel={() => setConfirming(null)}
                        onConfirm={() =>
                          void run(m, () => roomsApi.removeMember(roomId, m.pubkey), `${who} removed`)
                        }
                        iconOnly
                        disabled={busyKey !== null}
                        ariaLabel={`Remove ${who}`}
                      />
                    )}
                  </div>
                </div>
              );
            })
          )}
        </div>
      ) : error ? null : (
        <Skeleton className="h-40 w-full rounded-none" />
      )}
      <p className="font-mono text-[11px] leading-relaxed text-muted-foreground">
        People become members when they join. A guest can read but not post; an admin can also manage the room.
        {members?.some((m) => (m.permission & PERM_ROLE_MASK) === PERM_READ_ONLY)
          ? " A member marked read only can still post: the mesh only stops guests."
          : ""}{" "}
        Someone you remove can join again with the password.
      </p>
    </div>
  );
}

function StatusTab({
  status,
  error,
  refreshing,
  onRefresh,
}: {
  status: RoomStatus | undefined;
  error: string | null;
  refreshing: boolean;
  onRefresh: () => void;
}) {
  const dash = "—";
  const clear = async (id: number) => {
    try {
      await roomsApi.clearStats(id);
      toast.success("Stats reset");
      onRefresh();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Failed to reset stats");
    }
  };
  const s = status?.running ? status : undefined;
  return (
    <div className="space-y-4">
      <TabToolbar label="live room stats · updates every 5s">
        <ClearStatsButton disabled={!s} onClear={() => s && void clear(s.id)} />
        <RefreshButton spinning={refreshing} onClick={onRefresh} />
      </TabToolbar>
      {error ? <LoadErrorAlert message={error} onRetry={onRefresh} /> : null}
      {!s ? (
        <div className="panel">
          <Empty text={status ? "the room isn't running" : "waiting for stats"} />
        </div>
      ) : (
        <div className="grid grid-cols-2 gap-px border border-border bg-border md:grid-cols-3 lg:grid-cols-6">
          <StatTile label="Uptime" value={formatUptime(s.uptimeSecs)} icon={<Clock className="size-3.5" />} />
          <StatTile label="Members" value={`${s.members}`} icon={<Users className="size-3.5" />} />
          <StatTile label="Posts kept" value={`${s.posts}`} icon={<MessageSquare className="size-3.5" />} />
          <StatTile
            label="Last post"
            value={s.lastPostAt === null ? dash : timeAgo(s.lastPostAt) === "now" ? "now" : `${timeAgo(s.lastPostAt)} ago`}
          />
          <StatTile label="Posts received" value={`${s.postsReceived}`} accent />
          <StatTile label="Posts sent out" value={`${s.postsPushed}`} accent />
          <StatTile
            label="Battery"
            value={s.batteryMv === null ? dash : formatBattery(s.batteryMv)}
            icon={<Battery className="size-3.5" />}
          />
          <StatTile
            label="Noise floor"
            value={s.noiseFloor === null ? dash : `${s.noiseFloor}dBm`}
            icon={<Wifi className="size-3.5" />}
          />
          <StatTile
            label="Last SNR"
            value={s.lastSnr === null ? dash : `${s.lastSnr.toFixed(1)}dB`}
            icon={<Signal className="size-3.5" />}
          />
          <StatTile
            label="Last RSSI"
            value={s.lastRssi === null ? dash : `${s.lastRssi}dBm`}
            icon={<Signal className="size-3.5" />}
          />
          <StatTile label="TX air" value={formatUptime(s.txAirSecs)} />
          <StatTile label="RX air" value={formatUptime(s.rxAirSecs)} />
          <StatTile label="Pkts recv" value={`${s.packetsReceived}`} />
          <StatTile label="Flood TX" value={`${s.floodTx}`} />
          <StatTile label="Flood RX" value={`${s.floodRx}`} />
          <StatTile label="Direct TX" value={`${s.directTx}`} />
          <StatTile label="Direct RX" value={`${s.directRx}`} />
          <div className="bg-card" />
        </div>
      )}
    </div>
  );
}
