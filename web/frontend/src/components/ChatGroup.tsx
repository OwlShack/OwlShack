import type { ReactNode } from "react";
import { PeerAvatar } from "@/components/PeerAvatar";
import { formatDateTime, formatShortTime } from "@/lib/format";
import { cn } from "@/lib/utils";

export function chatBubbleClass(own: boolean): string {
  return cn(
    "px-3 py-1.5 rounded-sm border text-sm leading-snug whitespace-pre-wrap wrap-break-word select-none sm:select-auto",
    own ? "bg-primary/15 border-primary/30 text-foreground" : "bg-card border-border",
  );
}

// ChatGroup is a run of messages from one sender: avatar, name and time over its bubbles, own ones on the right.
export function ChatGroup({
  own,
  avatarName,
  label,
  receivedAt,
  children,
}: {
  own: boolean;
  avatarName: string;
  label: string;
  receivedAt: string;
  children: ReactNode;
}) {
  return (
    <div className={cn("flex gap-2", own ? "flex-row-reverse" : "flex-row")}>
      <div className="shrink-0 pt-0.5">
        <PeerAvatar name={avatarName} size="sm" />
      </div>
      <div
        className={cn(
          "max-w-[90%] sm:max-w-[68%] flex flex-col gap-1",
          own ? "items-end" : "items-start",
        )}
      >
        <div className="flex items-baseline gap-2 px-1">
          <span className="font-mono text-[10px] uppercase tracking-[0.08em] text-muted-foreground">
            {label}
          </span>
          <span
            className="font-mono text-[10px] tabular-nums text-muted-foreground/60"
            title={formatDateTime(receivedAt)}
          >
            {formatShortTime(receivedAt)}
          </span>
        </div>
        {children}
      </div>
    </div>
  );
}
