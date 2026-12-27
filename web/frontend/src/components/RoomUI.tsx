import { AlertTriangle } from "lucide-react";
import { RunningPill } from "@/components/StatusIndicator";
import type { RoomStatus } from "@/lib/roomsApi";
import { cn } from "@/lib/utils";

// A room just added or saved has no status until it starts, which is not the same as stopped.
export function RoomStatePill({ status, className }: { status: RoomStatus | undefined; className?: string }) {
  if (status) return <RunningPill running={status.running} className={className} />;
  return (
    <div
      className={cn(
        "inline-flex items-center border border-border px-2 py-0.5 font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground",
        className,
      )}
    >
      starting
    </div>
  );
}

export function OpenRoomWarning() {
  return (
    <div className="flex items-start gap-2 border border-warning/40 bg-warning/5 px-3 py-2 font-mono text-[11px] text-warning">
      <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
      <span>No room password: anyone in range can join and post.</span>
    </div>
  );
}
