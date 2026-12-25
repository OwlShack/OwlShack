import { useEffect, useId, useRef, useState } from "react";
import { Loader2, Trash2 } from "lucide-react";
import { toast } from "sonner";
import { Field, PATH_HASH_SIZE_OPTIONS, SelectField, SwitchRow, TextField } from "@/components/ConfigFields";
import { PW_UNTOUCHED, PasswordField, SectionSave } from "@/components/NodeUI";
import { PositionPicker, round6 } from "@/components/PositionPicker";
import { RegionListEditor } from "@/components/RegionListEditor";
import { regionName } from "@/components/RegionSelect";
import { NESTING_HINT } from "@/components/RegionTree";
import { OpenRoomWarning } from "@/components/RoomUI";
import { SectionTitle } from "@/components/SectionTitle";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Textarea } from "@/components/ui/textarea";
import type { RepeaterRegion } from "@/lib/configApi";
import {
  MAX_OWNER_INFO_BYTES,
  byteLength,
  passwordError,
  roomInput,
  roomNameError,
  roomsApi,
  type ConfigRoom,
  type RoomInput,
  type RoomRegionsInput,
} from "@/lib/roomsApi";

type SectionProps = { room: ConfigRoom; onSaved: (room: ConfigRoom) => void };
// Each save sends the whole room, so two at once would put back what the other changed.
type SavingProps = { saving: boolean; setSaving: (v: boolean) => void };

export function RoomSettings({
  room,
  posts,
  onSaved,
  onDeleted,
}: SectionProps & { posts: number | undefined; onDeleted: () => void }) {
  const [saving, setSaving] = useState(false);
  const section = { room, onSaved, saving, setSaving };
  return (
    <div className="space-y-8">
      <IdentitySection {...section} />
      <AccessSection {...section} />
      <DeliverySection {...section} />
      <RegionsSection room={room} onSaved={onSaved} />
      <DeleteSection room={room} posts={posts} onDeleted={onDeleted} />
    </div>
  );
}

const str = (v: number | null): string => (v === null ? "" : String(v));
const per = (v: number | null, unit: number): string => (v === null ? "" : String(v / unit));

// NaN is not a number the user meant, so it blocks the save rather than being sent as blank.
const num = (s: string): number | null => (s.trim() === "" ? null : Number(s));
const badNumber = (...vs: string[]): boolean => vs.some((v) => Number.isNaN(num(v)));

// Each section saves only its own fields, over the rest as last stored, so the others keep their unsaved edits.
function useSectionSave({ room, onSaved, setSaving }: SectionProps & SavingProps) {
  const [busy, setBusy] = useState(false);
  const save = async (change: Partial<RoomInput>, ok: string): Promise<boolean> => {
    setBusy(true);
    setSaving(true);
    try {
      onSaved(await roomsApi.update(room.id, roomInput(room, change)));
      toast.success(ok);
      return true;
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Save failed");
      return false;
    } finally {
      setBusy(false);
      setSaving(false);
    }
  };
  return { busy, save };
}

function ErrorHint({ text }: { text: string }) {
  return <span className="text-destructive">{text}</span>;
}

function IdentitySection({ room, onSaved, saving, setSaving }: SectionProps & SavingProps) {
  const { busy, save } = useSectionSave({ room, onSaved, saving, setSaving });
  const [name, setName] = useState(room.name);
  const [lat, setLat] = useState(str(room.latitude));
  const [lon, setLon] = useState(str(room.longitude));
  const [privateKey, setPrivateKey] = useState("");

  useEffect(() => {
    setName(room.name);
    setLat(str(room.latitude));
    setLon(str(room.longitude));
  }, [room.name, room.latitude, room.longitude]);

  const nameErr = name.trim() === "" ? "a room needs a name" : roomNameError(name);
  const positionErr = badNumber(lat, lon)
    ? "not a number"
    : (lat.trim() === "") !== (lon.trim() === "")
      ? "latitude and longitude go together"
      : null;

  return (
    <section className="panel">
      <SectionTitle eyebrow="identity" title="Room" />
      <div className="grid grid-cols-1 gap-4 p-4 sm:grid-cols-2">
        <TextField
          label="Name"
          value={name}
          onChange={setName}
          invalid={nameErr !== null}
          hint={nameErr ? <ErrorHint text={nameErr} /> : "shown on the mesh and in adverts"}
        />
        <TextField label="Public key" value={room.pubkey} onChange={() => {}} disabled hint="the room's address on the mesh" />
        <TextField label="Latitude" value={lat} onChange={setLat} placeholder="blank = no position" invalid={positionErr !== null} />
        <TextField label="Longitude" value={lon} onChange={setLon} placeholder="blank = no position" invalid={positionErr !== null} />
        {positionErr ? (
          <p role="alert" className="font-mono text-[10px] text-destructive sm:col-span-2">
            {positionErr}
          </p>
        ) : null}
        <PositionPicker
          className="sm:col-span-2"
          lat={parseFloat(lat)}
          lon={parseFloat(lon)}
          onPick={(la, lo) => {
            setLat(round6(la));
            setLon(round6(lo));
          }}
        />
        <div className="sm:col-span-2">
          <TextField
            label="Replace private key"
            type="password"
            value={privateKey}
            onChange={setPrivateKey}
            placeholder="blank = keep the current key"
            hint="gives the room a new address: members have to add it and join again. A MeshCore private key (128 hex) or a seed"
          />
        </div>
        <div className="sm:col-span-2">
          <SectionSave
            busy={busy}
            disabled={saving || nameErr !== null || positionErr !== null}
            onClick={async () => {
              const saved = await save(
                {
                  name: name.trim(),
                  latitude: num(lat),
                  longitude: num(lon),
                  privateKey: privateKey.trim() || null,
                },
                "Room saved",
              );
              if (saved) setPrivateKey("");
            }}
          />
        </div>
      </div>
    </section>
  );
}

function AccessSection({ room, onSaved, saving, setSaving }: SectionProps & SavingProps) {
  const { busy, save } = useSectionSave({ room, onSaved, saving, setSaving });
  const [admin, setAdmin] = useState(PW_UNTOUCHED);
  const [guest, setGuest] = useState(PW_UNTOUCHED);
  const [allowReadOnly, setAllowReadOnly] = useState(room.allowReadOnly);
  const [ownerInfo, setOwnerInfo] = useState(room.ownerInfo);
  const ownerId = useId();

  useEffect(() => {
    setAllowReadOnly(room.allowReadOnly);
    setOwnerInfo(room.ownerInfo);
  }, [room.allowReadOnly, room.ownerInfo]);

  const adminErr = passwordError(admin.value);
  const guestErr =
    passwordError(guest.value) ??
    (guest.value !== "" && guest.value === admin.value ? "must differ from the admin password" : null);
  const open = guest.dirty ? guest.value === "" : !room.guestPasswordSet;
  const ownerBytes = byteLength(ownerInfo);
  const ownerOver = ownerBytes > MAX_OWNER_INFO_BYTES;

  return (
    <section className="panel">
      <SectionTitle eyebrow="who can join" title="Access & owner" />
      <div className="grid grid-cols-1 gap-4 p-4 sm:grid-cols-2">
        <PasswordField
          label="Admin password"
          isSet={room.adminPasswordSet}
          state={admin}
          onState={setAdmin}
          required
          error={adminErr}
          help="for managing the room"
        />
        <PasswordField
          label="Room password"
          isSet={room.guestPasswordSet}
          state={guest}
          onState={setGuest}
          error={guestErr}
          help="for reading and posting"
        />
        {open ? (
          <div className="sm:col-span-2">
            <OpenRoomWarning />
          </div>
        ) : null}
        <div className="sm:col-span-2">
          <SwitchRow
            label="Read-only guests"
            hint="Someone with a wrong password can still join, to read but not post."
            checked={allowReadOnly}
            onChange={setAllowReadOnly}
          />
        </div>
        <div className="sm:col-span-2">
          <Field
            label="Owner info"
            htmlFor={ownerId}
            hint={
              <span className={ownerOver ? "text-destructive" : undefined}>
                who runs this room; anyone who joins can ask for it · {ownerBytes}/{MAX_OWNER_INFO_BYTES} bytes
              </span>
            }
          >
            <Textarea
              id={ownerId}
              aria-describedby={`${ownerId}-hint`}
              aria-invalid={ownerOver || undefined}
              value={ownerInfo}
              onChange={(e) => setOwnerInfo(e.target.value)}
              rows={3}
              placeholder="contact / location"
              className="resize-y rounded-none border-border bg-background font-mono text-base md:text-sm"
            />
          </Field>
        </div>
        <div className="sm:col-span-2">
          <SectionSave
            busy={busy}
            disabled={saving || adminErr !== null || guestErr !== null || ownerOver}
            onClick={async () => {
              const saved = await save(
                {
                  ownerInfo,
                  allowReadOnly,
                  adminPassword: admin.value === "" ? null : admin.value,
                  guestPassword: guest.dirty ? guest.value : null,
                },
                "Access saved",
              );
              if (saved) {
                setAdmin(PW_UNTOUCHED);
                setGuest(PW_UNTOUCHED);
              }
            }}
          />
        </div>
      </div>
    </section>
  );
}

function DeliverySection({ room, onSaved, saving, setSaving }: SectionProps & SavingProps) {
  const { busy, save } = useSectionSave({ room, onSaved, saving, setSaving });
  const [keepPosts, setKeepPosts] = useState(str(room.keepPosts));
  const [advert, setAdvert] = useState(per(room.advertInterval, 60));
  const [floodAdvert, setFloodAdvert] = useState(per(room.floodAdvertInterval, 3600));
  const [pathHashSize, setPathHashSize] = useState(str(room.pathHashSize));
  const [multiAcks, setMultiAcks] = useState(str(room.multiAcks));

  useEffect(() => {
    setKeepPosts(str(room.keepPosts));
    setAdvert(per(room.advertInterval, 60));
    setFloodAdvert(per(room.floodAdvertInterval, 3600));
    setPathHashSize(str(room.pathHashSize));
    setMultiAcks(str(room.multiAcks));
  }, [room.keepPosts, room.advertInterval, room.floodAdvertInterval, room.pathHashSize, room.multiAcks]);

  const secs = (s: string, unit: number) => {
    const n = num(s);
    return n === null ? null : Math.round(n * unit);
  };
  const bad = badNumber(keepPosts, advert, floodAdvert, multiAcks);
  const fewer = num(keepPosts) !== null && room.keepPosts !== null && Number(keepPosts) < room.keepPosts;

  return (
    <section className="panel">
      <SectionTitle eyebrow="history and radio" title="Posts & adverts" />
      <div className="grid grid-cols-1 gap-4 p-4 sm:grid-cols-2">
        <TextField
          label="Posts to keep"
          value={keepPosts}
          onChange={setKeepPosts}
          placeholder="500"
          hint={
            fewer ? (
              <span className="text-warning">saving this deletes the oldest posts past {keepPosts}</span>
            ) : (
              "32-10000 · the oldest go first · default 500"
            )
          }
        />
        <SelectField
          label="Path hash size"
          value={pathHashSize}
          options={[{ value: "", label: "Same as Settings" }, ...PATH_HASH_SIZE_OPTIONS]}
          onChange={setPathHashSize}
          hint="width of each hop hash in the room's flood packets"
        />
        <TextField
          label="Zero-hop advert interval (minutes)"
          value={advert}
          onChange={setAdvert}
          placeholder="0"
          hint="direct neighbours only · 0 = off (default) · else 60-240"
        />
        <TextField
          label="Flood advert interval (hours)"
          value={floodAdvert}
          onChange={setFloodAdvert}
          placeholder="47"
          hint="mesh-wide · 0 = off · else 3-168 · default 47"
        />
        <TextField
          label="Multi ACKs"
          value={multiAcks}
          onChange={setMultiAcks}
          placeholder="0"
          hint="extra copies of the receipts it sends for posts · firmware multi.acks"
        />
        {bad ? (
          <p role="alert" className="self-end font-mono text-[11px] text-destructive">
            One of these is not a number.
          </p>
        ) : null}
        <div className="sm:col-span-2">
          <SectionSave
            busy={busy}
            disabled={saving || bad}
            onClick={() =>
              void save(
                {
                  keepPosts: num(keepPosts),
                  advertInterval: secs(advert, 60),
                  floodAdvertInterval: secs(floodAdvert, 3600),
                  pathHashSize: num(pathHashSize),
                  multiAcks: num(multiAcks),
                },
                "Posts & adverts saved",
              )
            }
          />
        </div>
      </div>
    </section>
  );
}

// The firmware finds a region by name with any leading "#" ignored, so "#akl" is akl.
const bare = (n: string) => n.replace(/^#/, "");

const withWildcard = (regions: RepeaterRegion[]): RepeaterRegion[] =>
  regions.some((r) => r.name === "*") ? regions : [{ name: "*", parent: "", denyFlood: false }, ...regions];

function RegionsSection({ room, onSaved }: SectionProps) {
  const [busy, setBusy] = useState(false);
  const busyRef = useRef(false);
  // What a save in flight will store, shown until it answers.
  const [pending, setPending] = useState<RoomRegionsInput | null>(null);
  const shown = pending ?? room;
  const regions = withWildcard(shown.regions);
  const { homeRegion, floodScope } = shown;

  const change = async (part: Partial<RoomRegionsInput>, ok?: string): Promise<boolean> => {
    if (busyRef.current) return false;
    const next = { regions, homeRegion, floodScope, ...part };
    busyRef.current = true;
    setBusy(true);
    setPending(next);
    try {
      onSaved(await roomsApi.setRegions(room.id, next));
      if (ok) toast.success(ok);
      return true;
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Region update failed");
      return false;
    } finally {
      busyRef.current = false;
      setBusy(false);
      setPending(null);
    }
  };
  const withRegion = (name: string, part: Partial<RepeaterRegion>) =>
    regions.map((r) => (r.name === name ? { ...r, ...part } : r));

  // The firmware's default is one of its own regions, and a "$" region has no key here.
  const choices = regions
    .filter((r) => r.name !== "*" && !r.name.startsWith("$"))
    .map((r) => ({ name: bare(r.name), parent: r.parent === "*" ? "*" : bare(r.parent) }));

  return (
    <section className="panel">
      <SectionTitle eyebrow="scoping" title="Regions" />
      <div className="space-y-4 p-4">
        <p className="font-mono text-[11px] leading-relaxed text-muted-foreground">
          The regions this room knows, so it can answer someone in the region they wrote from.{" "}
          <span className="text-foreground">*</span> is traffic sent with no region. A room never relays other
          people's traffic. Changes here save at once. {NESTING_HINT}
        </p>
        <RegionListEditor
          regions={regions}
          home={homeRegion}
          busy={busy}
          scope={{
            value: floodScope,
            choices,
            onChange: (v) => {
              const name = regionName(v);
              void change({
                floodScope: v,
                regions: regions.map((r) => (r.name !== "*" && bare(r.name) === name ? { ...r, denyFlood: false } : r)),
              });
            },
            hint: "its flood adverts, the posts it sends out, and replies it can't scope to the request; picking one allows flood on it · firmware region default",
          }}
          onHome={(h) => change({ homeRegion: h })}
          onMove={(name, parent) => change({ regions: withRegion(name, { parent }) }, "Region moved")}
          onDeny={(name, denyFlood) => change({ regions: withRegion(name, { denyFlood }) })}
          onRemove={(name) =>
            change(
              {
                regions: regions.filter((r) => r.name !== name),
                ...(homeRegion === name ? { homeRegion: "*" } : {}),
                ...(regionName(floodScope) === bare(name) ? { floodScope: "everywhere" as const } : {}),
              },
              "Region removed",
            )
          }
          onAdd={(name, parent) =>
            change({ regions: [...regions, { name, parent, denyFlood: false }] }, "Region added")
          }
        />
      </div>
    </section>
  );
}

function DeleteSection({
  room,
  posts,
  onDeleted,
}: {
  room: ConfigRoom;
  posts: number | undefined;
  onDeleted: () => void;
}) {
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);

  const remove = async () => {
    setBusy(true);
    try {
      await roomsApi.remove(room.id);
      toast.success(`Room "${room.name}" deleted`);
      onDeleted();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Failed to delete the room");
      setBusy(false);
    }
  };

  return (
    <section className="panel">
      <SectionTitle eyebrow="danger" title="Delete room" />
      <div className="flex flex-wrap items-center justify-between gap-3 p-4">
        <p className="min-w-0 flex-1 basis-60 font-mono text-[11px] text-muted-foreground">
          Takes the room off the mesh and deletes its posts, members and identity.
        </p>
        <Button
          variant="ghost"
          size="sm"
          onClick={() => setAsking(true)}
          className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground hover:text-destructive"
        >
          <Trash2 className="size-3" /> delete room
        </Button>
      </div>
      <Dialog open={asking} onOpenChange={setAsking}>
        <DialogContent className="rounded-none sm:max-w-md">
          <DialogHeader>
            <DialogTitle className="font-mono text-sm uppercase tracking-widest wrap-anywhere">
              Delete {room.name}?
            </DialogTitle>
            <DialogDescription asChild>
              <div className="space-y-2 text-left">
                <p>This can't be undone. You lose:</p>
                <ul className="list-disc space-y-1 pl-5">
                  <li>{posts === undefined ? "every post in it" : posts === 1 ? "its 1 post" : `its ${posts} posts`}</li>
                  <li>its members and their roles</li>
                  <li>its identity: a new room gets a new address, even with the same name</li>
                </ul>
                <p>Members keep the posts they already have.</p>
              </div>
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button
              variant="ghost"
              size="sm"
              onClick={() => setAsking(false)}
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
              delete room
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </section>
  );
}
