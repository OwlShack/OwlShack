import { useState, type ReactNode } from "react";
import { ExternalLink, Hash, Plus, UserPlus } from "lucide-react";
import { CoordLink } from "@/components/CoordLink";
import { PeerAvatar } from "@/components/PeerAvatar";
import { PeerTypePill } from "@/components/StatusIndicator";
import type { ContactPrefill, ContactType } from "@/components/AddContactDialog";
import { Button } from "@/components/ui/button";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { truncateMid } from "@/lib/format";
import { cn } from "@/lib/utils";

// `targets` maps a channel's hash-stripped, lowercased name to its real configured name.
export interface ChannelLinkCtx {
  targets: Map<string, string>;
  onOpen: (realName: string) => void;
  onAdd: (bareName: string) => void;
}

// Alternatives are tried in order at each position, so tokens never overlap (a URL swallows its own "#frag").
const TOKEN_RE = new RegExp(
  [
    "(?<contact><[0-9a-fA-F]{64}:[1-4]:[^>]*>)",
    "(?<url>https?:\\/\\/[^\\s<>]+)",
    "(?<coord>(?<![\\d.])-?\\d{1,3}\\.\\d+\\s*,\\s*-?\\d{1,3}\\.\\d+(?![\\d.]))",
    "(?<mention>@\\[[^\\]]+\\])",
    "(?<channel>(?<![\\w#])#\\w[\\w-]*)",
  ].join("|"),
  "g",
);

const CONTACT_TYPE_BY_INT: Record<string, ContactType> = {
  "1": "CHAT",
  "2": "REPEATER",
  "3": "ROOM",
  "4": "SENSOR",
};

const COORD_RE = /^(-?\d{1,3}\.\d+)\s*,\s*(-?\d{1,3}\.\d+)$/;

// UI matching only: the firmware keys a channel's PSK off the exact name, so `#Weather` ≠ `#weather`.
export function channelKey(name: string): string {
  return name.replace(/^#/, "").toLowerCase();
}

// null when out of range, so the caller leaves the token as plain text.
function parseCoord(s: string): { lat: number; lon: number } | null {
  const m = COORD_RE.exec(s.trim());
  if (!m) return null;
  const lat = parseFloat(m[1]);
  const lon = parseFloat(m[2]);
  if (!Number.isFinite(lat) || !Number.isFinite(lon)) return null;
  if (lat < -90 || lat > 90 || lon < -180 || lon > 180) return null;
  return { lat, lon };
}

// Trailing sentence punctuation usually isn't part of a URL ("see https://x.").
const TRAILING_PUNCT_RE = /[.,;:!?'")\]}]+$/;
function splitTrailingPunct(url: string): { url: string; trailing: string } {
  const m = TRAILING_PUNCT_RE.exec(url);
  if (!m) return { url, trailing: "" };
  return { url: url.slice(0, m.index), trailing: url.slice(m.index) };
}

// MessageText renders a message's links, coordinates, mentions, contact cards and #channels; with no handler, cards and #channels are display only.
export function MessageText({
  text,
  ownName,
  ownPubkey,
  onAddContact,
  channelCtx,
}: {
  text: string;
  ownName: string;
  ownPubkey: string | null;
  onAddContact?: (prefill: ContactPrefill) => void;
  channelCtx?: ChannelLinkCtx;
}) {
  const parts: ReactNode[] = [];
  let last = 0;
  let key = 0;
  for (const match of text.matchAll(TOKEN_RE)) {
    const idx = match.index ?? 0;
    const token = match[0];
    const g = match.groups ?? {};

    // Skipped without consuming, so an out-of-range coordinate falls into the next text slice.
    const coord = g.coord ? parseCoord(token) : null;
    if (g.coord && !coord) continue;

    if (idx > last) parts.push(text.slice(last, idx));

    if (g.contact) {
      const m = /^<([0-9a-fA-F]{64}):([1-4]):([^>]*)>$/.exec(token);
      if (m) {
        parts.push(
          <ContactCard
            key={`c-${key++}`}
            pubkey={m[1].toLowerCase()}
            type={CONTACT_TYPE_BY_INT[m[2]]}
            name={m[3]}
            ownPubkey={ownPubkey}
            onAdd={onAddContact}
          />,
        );
      } else {
        parts.push(token);
      }
    } else if (g.url) {
      const { url, trailing } = splitTrailingPunct(token);
      parts.push(<UrlLink key={`u-${key++}`} url={url} />);
      if (trailing) parts.push(trailing);
    } else if (g.coord && coord) {
      parts.push(
        <CoordLink key={`g-${key++}`} lat={coord.lat} lon={coord.lon} raw={token} />,
      );
    } else if (g.mention) {
      const target = token.slice(2, -1);
      const isSelf = target === ownName;
      parts.push(
        <span
          key={`m-${key++}`}
          className={cn(
            "px-1 -mx-0.5 rounded-sm font-medium",
            isSelf
              ? "bg-warning/20 text-warning"
              : "text-primary font-semibold",
          )}
        >
          @{target}
        </span>,
      );
    } else if (g.channel) {
      parts.push(
        channelCtx ? <ChannelChip key={`ch-${key++}`} raw={token} channels={channelCtx} /> : token,
      );
    }
    last = idx + token.length;
  }
  if (last < text.length) parts.push(text.slice(last));
  return <>{parts}</>;
}

// A hashtag carries no key, so an unknown channel goes through the Add Channel dialog.
function ChannelChip({
  raw,
  channels,
}: {
  raw: string;
  channels: ChannelLinkCtx;
}) {
  const bare = raw.slice(1); // strip the '#' sigil (for display + prefill)
  // channelKey, so this can't drift from how the target map was keyed.
  const target = channels.targets.get(channelKey(raw));
  const isAdded = target !== undefined;
  return (
    <button
      type="button"
      onClick={(e) => {
        e.stopPropagation();
        if (isAdded) channels.onOpen(target);
        else channels.onAdd(bare);
      }}
      title={isAdded ? `Open ${raw}` : `Add channel ${raw}`}
      className={cn(
        "inline-flex items-center gap-0.5 rounded-sm px-1 -mx-0.5 font-medium align-baseline",
        isAdded
          ? "text-primary hover:bg-primary/10"
          : "text-info hover:bg-info/10",
      )}
    >
      <Hash className="size-3 shrink-0" />
      {bare}
      {!isAdded && <Plus className="size-2.5 shrink-0 opacity-70" />}
    </button>
  );
}

// Adding routes through the pre-filled Add Contact modal so the user reviews first.
function ContactCard({
  pubkey,
  type,
  name,
  ownPubkey,
  onAdd,
}: {
  pubkey: string;
  type?: ContactType;
  name: string;
  ownPubkey: string | null;
  onAdd?: (prefill: ContactPrefill) => void;
}) {
  const isSelf = !!ownPubkey && pubkey.toLowerCase() === ownPubkey.toLowerCase();
  const displayName = name.trim() || "unknown";
  return (
    <div className="my-1 max-w-[18rem] select-text rounded-sm border border-border bg-background/60 p-2.5">
      <div className="flex items-center gap-2">
        <PeerAvatar name={displayName} size="sm" />
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5">
            <span className="truncate text-sm font-medium">{displayName}</span>
            {type && <PeerTypePill type={type} />}
          </div>
          <code className="mt-0.5 block truncate font-mono text-[10px] text-muted-foreground">
            {truncateMid(pubkey, 6, 6)}
          </code>
        </div>
      </div>
      {isSelf ? (
        <div className="mt-2 border border-dashed border-border py-1.5 text-center font-mono text-[10px] uppercase tracking-widest text-muted-foreground/70">
          This is you
        </div>
      ) : onAdd ? (
        <button
          type="button"
          onClick={(e) => {
            e.stopPropagation();
            onAdd({ pubkey, name: name.trim(), type });
          }}
          className="mt-2 inline-flex w-full items-center justify-center gap-1.5 border border-primary/40 bg-primary/10 py-1.5 font-mono text-[11px] uppercase tracking-widest text-primary transition-colors hover:bg-primary/20"
        >
          <UserPlus className="size-3.5" /> Add Contact
        </button>
      ) : null}
    </div>
  );
}

// Message text is untrusted, so opening is confirmed; the tokenizer admits only http/https.
function UrlLink({ url }: { url: string }) {
  const [open, setOpen] = useState(false);
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          type="button"
          onClick={(e) => e.stopPropagation()}
          className="break-all text-left text-info underline decoration-dotted underline-offset-2 hover:text-info/80"
        >
          {url}
        </button>
      </PopoverTrigger>
      <PopoverContent
        align="start"
        onClick={(e) => e.stopPropagation()}
        className="w-72 space-y-2 rounded-none p-3"
      >
        <p className="label-overline">Open external link?</p>
        <p className="break-all font-mono text-[11px] text-muted-foreground">
          {url}
        </p>
        <div className="flex justify-end gap-2 pt-1">
          <Button
            variant="ghost"
            size="xs"
            onClick={() => setOpen(false)}
            className="font-mono uppercase tracking-widest"
          >
            Cancel
          </Button>
          <Button
            size="xs"
            onClick={() => {
              window.open(url, "_blank", "noopener,noreferrer");
              setOpen(false);
            }}
            className="font-mono uppercase tracking-widest"
          >
            <ExternalLink className="size-3" /> Open
          </Button>
        </div>
      </PopoverContent>
    </Popover>
  );
}
