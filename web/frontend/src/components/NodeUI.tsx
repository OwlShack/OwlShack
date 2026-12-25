import { useId, useState, type ReactNode } from "react";
import { CircleDashed, Loader2, RefreshCw, RotateCcw, Save } from "lucide-react";
import { Field } from "@/components/ConfigFields";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { cn } from "@/lib/utils";

// Shared by the pages of the nodes we run: RepeaterNodePage and RoomDetailPage.

export function TabToolbar({
  label,
  count,
  children,
}: {
  label: string;
  count?: number;
  children: ReactNode;
}) {
  return (
    <div className="flex items-center justify-between gap-2">
      <div className="flex items-baseline gap-3">
        <span className={cn("label-overline", !count && "hidden sm:inline")}>{label}</span>
        {count !== undefined && count > 0 && (
          <span className="font-mono text-[10px] uppercase tracking-[0.12em] text-muted-foreground/70 tabular-nums">
            {count}
          </span>
        )}
      </div>
      <div className="flex items-center gap-2">{children}</div>
    </div>
  );
}

export function RefreshButton({
  spinning,
  disabled,
  onClick,
}: {
  spinning: boolean;
  disabled?: boolean;
  onClick: () => void;
}) {
  return (
    <Button
      variant="outline"
      size="sm"
      onClick={onClick}
      disabled={disabled}
      className="rounded-none font-mono text-[10px] uppercase tracking-[0.12em]"
    >
      <RefreshCw className={cn("size-3", spinning && "animate-spin")} />
      refresh
    </Button>
  );
}

export function Empty({ text }: { text: string }) {
  return (
    <div className="flex flex-col items-center gap-2 py-10 text-muted-foreground">
      <CircleDashed className="size-5" />
      <span className="font-mono text-[11px] uppercase tracking-[0.12em]">{text}</span>
    </div>
  );
}

// ClearStatsButton asks before it zeroes a node's counters.
export function ClearStatsButton({ disabled, onClear }: { disabled: boolean; onClear: () => void }) {
  const [confirming, setConfirming] = useState(false);
  if (confirming) {
    return (
      <div className="inline-flex items-center gap-1 font-mono text-[10px] uppercase tracking-[0.12em]">
        <span className="text-muted-foreground mr-1">Reset counters?</span>
        <Button
          variant="destructive"
          size="xs"
          onClick={() => {
            setConfirming(false);
            onClear();
          }}
          className="font-mono uppercase tracking-widest"
        >
          yes
        </Button>
        <Button variant="ghost" size="xs" onClick={() => setConfirming(false)} className="font-mono uppercase tracking-widest">
          no
        </Button>
      </div>
    );
  }
  return (
    <Button
      variant="outline"
      size="sm"
      onClick={() => setConfirming(true)}
      disabled={disabled}
      className="rounded-none font-mono text-[10px] uppercase tracking-[0.12em]"
    >
      <RotateCcw className="size-3" />
      clear stats
    </Button>
  );
}

export function SectionSave({
  busy,
  disabled,
  onClick,
}: {
  busy: boolean;
  disabled: boolean;
  onClick: () => void;
}) {
  return (
    <div className="flex justify-end">
      <Button
        size="sm"
        onClick={onClick}
        disabled={disabled}
        className="rounded-none font-mono text-[11px] uppercase tracking-[0.12em]"
      >
        {busy ? <Loader2 className="size-3.5 animate-spin" /> : <Save className="size-3.5" />}
        save
      </Button>
    </div>
  );
}

export type PwState = { value: string; dirty: boolean };

export const PW_UNTOUCHED: PwState = { value: "", dirty: false };

// Empty + untouched = keep; typed = set; explicit clear = remove. A required one has no clear, and empty always keeps it.
export function PasswordField({
  label,
  isSet,
  state,
  onState,
  required = false,
  error,
  help,
}: {
  label: string;
  isSet: boolean;
  state: PwState;
  onState: (s: PwState) => void;
  required?: boolean;
  error?: string | null;
  help?: string;
}) {
  const id = useId();
  const willClear = !required && state.dirty && state.value === "";
  const hint = willClear && isSet
    ? "will be removed on save"
    : isSet
      ? "leave blank to keep the current password"
      : "optional";
  return (
    <Field
      label={label}
      htmlFor={id}
      hint={error ? <span className="text-destructive">{error}</span> : help ? `${hint} · ${help}` : hint}
    >
      <div className="flex items-center gap-2">
        <Input
          id={id}
          aria-describedby={`${id}-hint`}
          aria-invalid={error ? true : undefined}
          type="password"
          autoComplete="new-password"
          value={state.value}
          onChange={(e) => onState({ value: e.target.value, dirty: true })}
          placeholder={isSet ? "•••••• set" : "none"}
          className="h-9 font-mono text-base md:text-sm rounded-none border-border bg-background"
        />
        {isSet && !required && !willClear && (
          <button
            type="button"
            onClick={() => onState({ value: "", dirty: true })}
            aria-label={`clear ${label.toLowerCase()}`}
            className="shrink-0 min-h-10 sm:min-h-0 font-mono text-[10px] uppercase tracking-widest text-muted-foreground hover:text-destructive"
          >
            clear
          </button>
        )}
      </div>
    </Field>
  );
}
