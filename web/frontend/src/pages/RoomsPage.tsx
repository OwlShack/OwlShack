import { useCallback, useEffect, useId, useMemo, useState } from "react";
import { AlertTriangle, ChevronRight, CircleDashed, Loader2, MessageSquare, Plus, Users } from "lucide-react";
import { Link, useNavigate } from "react-router-dom";
import { toast } from "sonner";
import { SwitchRow, TextField } from "@/components/ConfigFields";
import { HeaderButton } from "@/components/HeaderButton";
import { LoadErrorAlert } from "@/components/LoadErrorAlert";
import { PageHeader } from "@/components/PageHeader";
import { PeerAvatar } from "@/components/PeerAvatar";
import { OpenRoomWarning, RoomStatePill } from "@/components/RoomUI";
import { SectionTitle } from "@/components/SectionTitle";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Skeleton } from "@/components/ui/skeleton";
import { useApiList } from "@/hooks/useApiList";
import { useWebSocket } from "@/hooks/useWebSocket";
import { timeAgo } from "@/lib/format";
import { useResume } from "@/lib/resume";
import { passwordError, roomNameError, roomsApi, type ConfigRoom, type RoomStatus } from "@/lib/roomsApi";

export function RoomsPage() {
  const { items: rooms, loading, error, reload, refresh } = useApiList<ConfigRoom>(
    "/api/config/rooms",
    "Failed to load rooms",
  );
  const { items: statuses, refresh: refreshStatus } = useApiList<RoomStatus>(
    "/api/rooms",
    "Failed to load room status",
  );
  const [adding, setAdding] = useState(false);
  const navigate = useNavigate();

  useEffect(() => {
    const id = setInterval(refreshStatus, 5000);
    return () => clearInterval(id);
  }, [refreshStatus]);

  const onWs = useCallback(
    (topic: string) => {
      if (topic === "rooms") refreshStatus();
    },
    [refreshStatus],
  );
  useWebSocket(["rooms"], onWs, true);
  useResume(() => {
    refresh();
    refreshStatus();
  });

  const statusById = useMemo(() => new Map((statuses ?? []).map((s) => [s.id, s])), [statuses]);

  return (
    <div className="space-y-4">
      <PageHeader
        title="Rooms"
        meta={
          rooms ? (
            <span className="font-mono text-sm text-muted-foreground tabular-nums">{rooms.length} hosted here</span>
          ) : null
        }
        actions={
          <HeaderButton tone="primary" icon={Plus} onClick={() => setAdding(true)}>
            add room
          </HeaderButton>
        }
      />

      {error ? <LoadErrorAlert message={error} onRetry={reload} /> : null}
      {loading && !rooms ? <Skeleton className="h-40 w-full rounded-none" /> : null}

      {rooms ? (
        <section className="panel overflow-hidden">
          <SectionTitle eyebrow="this node" title="Hosted rooms" />
          {rooms.length === 0 ? (
            <div className="flex flex-col items-center gap-3 px-6 py-14 text-center">
              <CircleDashed className="size-5 text-muted-foreground" />
              <p className="font-mono text-[11px] uppercase tracking-[0.12em] text-muted-foreground">
                No rooms yet
              </p>
              <p className="max-w-md text-sm text-muted-foreground">
                A room is a message board this node runs: people join it over the mesh, and it passes on the posts
                they missed.
              </p>
              <Button
                size="sm"
                onClick={() => setAdding(true)}
                className="rounded-none font-mono text-[11px] uppercase tracking-[0.12em]"
              >
                <Plus className="size-3.5" /> add room
              </Button>
            </div>
          ) : (
            <ul className="divide-y divide-border">
              {rooms.map((room) => (
                <RoomRow key={room.id} room={room} status={statusById.get(room.id)} />
              ))}
            </ul>
          )}
        </section>
      ) : null}

      <p className="font-mono text-[11px] leading-relaxed text-muted-foreground">
        These are rooms you run. To join a room someone else runs, open it from a companion's contacts.
      </p>

      {adding ? (
        <AddRoomDialog
          onClose={() => setAdding(false)}
          onAdded={(room) => {
            setAdding(false);
            navigate(`/rooms/${room.id}`);
          }}
        />
      ) : null}
    </div>
  );
}

function RoomRow({ room, status }: { room: ConfigRoom; status: RoomStatus | undefined }) {
  return (
    <li>
      <Link
        to={`/rooms/${room.id}`}
        className="group flex items-center gap-3 px-3 py-3.5 transition-colors hover:bg-muted/40 sm:gap-4 sm:px-4"
      >
        <PeerAvatar name={room.name} size="md" />
        <div className="min-w-0 flex-1 space-y-1.5">
          <div className="flex items-center gap-2">
            <h3 className="min-w-0 truncate font-mono text-sm font-semibold" title={room.name}>
              {room.name}
            </h3>
            <RoomStatePill status={status} className="shrink-0" />
          </div>
          {status && !status.running ? (
            <p className="flex items-start gap-1.5 font-mono text-[11px] text-destructive wrap-anywhere">
              <AlertTriangle className="mt-0.5 size-3 shrink-0" />
              {status.problem || "not running"}
            </p>
          ) : null}
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1 font-mono text-[11px] tabular-nums text-muted-foreground">
            <span className="inline-flex items-center gap-1.5">
              <Users className="size-3" />
              {status ? `${status.members} member${status.members === 1 ? "" : "s"}` : "—"}
            </span>
            <span className="inline-flex items-center gap-1.5">
              <MessageSquare className="size-3" />
              {status ? `${status.posts} post${status.posts === 1 ? "" : "s"}` : "—"}
            </span>
            {status ? <span>{lastPostLabel(status.lastPostAt)}</span> : null}
          </div>
        </div>
        <ChevronRight className="size-4 shrink-0 text-muted-foreground/40 transition-colors group-hover:text-primary" />
      </Link>
    </li>
  );
}

function lastPostLabel(at: string | null): string {
  if (at === null) return "nothing posted yet";
  const ago = timeAgo(at);
  return ago === "now" ? "last post just now" : `last post ${ago} ago`;
}

function AddRoomDialog({ onClose, onAdded }: { onClose: () => void; onAdded: (room: ConfigRoom) => void }) {
  const [name, setName] = useState("");
  const [adminPassword, setAdminPassword] = useState("");
  const [guestPassword, setGuestPassword] = useState("");
  const [allowReadOnly, setAllowReadOnly] = useState(false);
  const [privateKey, setPrivateKey] = useState("");
  const [saving, setSaving] = useState(false);
  const [refusal, setRefusal] = useState<string | null>(null);
  const refusalId = useId();

  const nameErr = roomNameError(name);
  const adminErr = passwordError(adminPassword);
  const guestErr =
    passwordError(guestPassword) ??
    (guestPassword !== "" && guestPassword === adminPassword ? "must differ from the admin password" : null);
  const ready = name.trim() !== "" && adminPassword.trim() !== "" && !nameErr && !adminErr && !guestErr;

  const submit = async () => {
    if (!ready || saving) return;
    setSaving(true);
    setRefusal(null);
    try {
      const room = await roomsApi.create({
        name: name.trim(),
        adminPassword,
        guestPassword,
        allowReadOnly,
        ...(privateKey.trim() !== "" ? { privateKey: privateKey.trim() } : {}),
      });
      toast.success(`Room "${room.name}" added`);
      onAdded(room);
    } catch (e) {
      setRefusal(e instanceof Error ? e.message : "Failed to add the room");
      setSaving(false);
    }
  };

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto rounded-none sm:max-w-lg">
        <DialogHeader>
          <DialogTitle className="font-mono text-sm uppercase tracking-widest">Add room</DialogTitle>
          <DialogDescription className="text-xs text-muted-foreground">
            A room this node hosts, with its own address on the mesh.
          </DialogDescription>
        </DialogHeader>
        <form
          className="min-w-0 space-y-4"
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
        >
          <TextField
            label="Name"
            value={name}
            onChange={setName}
            placeholder="Village noticeboard"
            invalid={nameErr !== null}
            hint={nameErr ? <FieldError text={nameErr} /> : "shown on the mesh and in adverts"}
          />
          <TextField
            label="Admin password"
            type="password"
            value={adminPassword}
            onChange={setAdminPassword}
            placeholder="required"
            invalid={adminErr !== null}
            hint={
              adminErr ? <FieldError text={adminErr} /> : "for managing the room over the mesh · at most 15 characters"
            }
          />
          <TextField
            label="Room password"
            type="password"
            value={guestPassword}
            onChange={setGuestPassword}
            placeholder="blank = open to anyone"
            invalid={guestErr !== null}
            hint={guestErr ? <FieldError text={guestErr} /> : "for reading and posting · give this one to your members"}
          />
          {guestPassword === "" ? <OpenRoomWarning /> : null}
          <SwitchRow
            label="Read-only guests"
            hint="Someone with a wrong password can still join, to read but not post."
            checked={allowReadOnly}
            onChange={setAllowReadOnly}
          />
          <TextField
            label="Private key"
            type="password"
            value={privateKey}
            onChange={setPrivateKey}
            placeholder="blank = generate a new identity"
            hint="only to bring over an existing room: a MeshCore private key (128 hex) or a seed"
          />
          {refusal ? (
            <p id={refusalId} role="alert" className="font-mono text-[11px] text-destructive wrap-anywhere">
              {refusal}
            </p>
          ) : null}
          <div className="flex justify-end gap-2 pt-1">
            <Button
              type="button"
              variant="ghost"
              size="sm"
              onClick={onClose}
              className="rounded-none font-mono text-[11px] uppercase tracking-[0.12em]"
            >
              cancel
            </Button>
            <Button
              type="submit"
              size="sm"
              disabled={!ready || saving}
              aria-describedby={refusal ? refusalId : undefined}
              className="rounded-none font-mono text-[11px] uppercase tracking-[0.12em]"
            >
              {saving ? <Loader2 className="size-3.5 animate-spin" /> : <Plus className="size-3.5" />}
              add room
            </Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function FieldError({ text }: { text: string }) {
  return <span className="text-destructive">{text}</span>;
}
