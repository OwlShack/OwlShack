import { useEffect, useState } from "react";
import { Loader2 } from "lucide-react";
import { toast } from "sonner";
import { SelectField, TextField } from "@/components/ConfigFields";
import { LoadErrorAlert } from "@/components/LoadErrorAlert";
import { SectionTitle } from "@/components/SectionTitle";
import { Button } from "@/components/ui/button";
import { useApiObject } from "@/hooks/useApiObject";
import { configApi, type ModemSwitch, type ModemSwitchSetting, type ModemTuning } from "@/lib/configApi";

const AGC_STEP = 4;
const AGC_MAX = 1020;

const SWITCHES = [
  { key: "rxBoost", label: "Receive boost", hint: "hears weaker signals for a little more power" },
  { key: "femRxGain", label: "Receive amplifier", hint: "the board's own amplifier in front of the radio" },
  { key: "femTxGain", label: "Transmit amplifier", hint: "full gain sends further than your TX power says; check your local limit" },
] as const;

type Form = Record<(typeof SWITCHES)[number]["key"], ModemSwitchSetting> & { agcMode: ModemSwitchSetting; agcSecs: string };

const formOf = (t: ModemTuning): Form => ({
  rxBoost: t.rxBoost.setting,
  femRxGain: t.femRxGain.setting,
  femTxGain: t.femTxGain.setting,
  agcMode: t.agcReset.settingSecs === null ? "modem" : t.agcReset.settingSecs === 0 ? "off" : "on",
  agcSecs: String(t.agcReset.settingSecs || t.agcReset.currentSecs || 32),
});

const options = (current: string | null) => [
  { value: "modem", label: "Leave to the modem" },
  { value: "on", label: "On" },
  { value: "off", label: "Off" },
].map((o) => (o.value === "modem" && current ? { ...o, label: `${o.label} (now ${current})` } : o));

const onOff = (s: ModemSwitch) => (s.current === null ? null : s.current ? "on" : "off");

// The KISS modem's own controls. Applied at once and on every connect, without the reconnect a radio change needs.
export function ModemTuningSection() {
  const { item, setItem, loading, error, reload } = useApiObject<ModemTuning>("/api/config/modem", "Failed to read the modem's controls");
  const [form, setForm] = useState<Form | null>(null);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    if (item) setForm(formOf(item));
  }, [item]);

  if (error) return <LoadErrorAlert message={error} onRetry={reload} />;
  if (!item || !form || !item.kiss) return null;

  const shown = SWITCHES.filter((s) => item[s.key].supported);
  const agc = item.agcReset;
  const none = shown.length === 0 && !agc.supported;
  const secs = Number(form.agcSecs);
  const agcBad = agc.supported && form.agcMode === "on" && !(Number.isInteger(secs) && secs >= AGC_STEP && secs <= AGC_MAX && secs % AGC_STEP === 0);
  const agcNow = agc.currentSecs === null ? null : agc.currentSecs === 0 ? "off" : `every ${agc.currentSecs} s`;
  const dirty = JSON.stringify(form) !== JSON.stringify(formOf(item));

  const save = async () => {
    setSaving(true);
    try {
      // A control this modem lacks goes back to "modem", so one kept from another board can't block the save.
      const pick = (k: (typeof SWITCHES)[number]["key"]) => (item[k].supported ? form[k] : "modem");
      const saved = await configApi.putModemTuning({
        rxBoost: pick("rxBoost"),
        femRxGain: pick("femRxGain"),
        femTxGain: pick("femTxGain"),
        agcResetSecs: !agc.supported || form.agcMode === "modem" ? null : form.agcMode === "off" ? 0 : secs,
      });
      setItem(saved);
      toast.success("Modem updated");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "The modem was not changed");
    } finally {
      setSaving(false);
    }
  };

  return (
    <section className="panel">
      <SectionTitle eyebrow="kiss modem" title="Receiver tuning" />
      <div className="space-y-4 p-4">
        {!item.connected ? (
          <div className="flex flex-wrap items-center justify-between gap-3">
            <p className="text-xs text-muted-foreground">The modem is not connected, so its controls can't be read.</p>
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={reload}
              disabled={loading}
              className="rounded-none font-mono text-[10px] uppercase tracking-[0.12em]"
            >
              {loading ? <Loader2 className="size-3 animate-spin" /> : null}
              check again
            </Button>
          </div>
        ) : none ? (
          <p className="text-xs text-muted-foreground">
            This modem has no controls to change here. They need MeshCore's KISS modem firmware 1.19 or later.
          </p>
        ) : (
          <>
            <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
              {shown.map((s) => (
                <SelectField
                  key={s.key}
                  label={s.label}
                  hint={s.hint}
                  value={form[s.key]}
                  options={options(onOff(item[s.key]))}
                  onChange={(v) => setForm({ ...form, [s.key]: v as ModemSwitchSetting })}
                />
              ))}
              {agc.supported ? (
                <SelectField
                  label="Receiver reset"
                  hint="restarts the radio's automatic gain now and then, in case a strong signal left it deaf"
                  value={form.agcMode}
                  options={options(agcNow)}
                  onChange={(v) => setForm({ ...form, agcMode: v as ModemSwitchSetting })}
                />
              ) : null}
              {agc.supported && form.agcMode === "on" ? (
                <TextField
                  label="Reset every (seconds)"
                  type="number"
                  value={form.agcSecs}
                  onChange={(v) => setForm({ ...form, agcSecs: v })}
                  invalid={agcBad}
                  hint={`${AGC_STEP} to ${AGC_MAX}, in steps of ${AGC_STEP}`}
                />
              ) : null}
            </div>
            <div className="flex flex-wrap items-center justify-between gap-3">
              <p className="flex-1 basis-64 font-mono text-[10px] text-muted-foreground/60">
                {dirty ? <span className="text-foreground">Not applied yet: Save at the top leaves these out. </span> : null}
                Applies at once, without reconnecting. After changing back to Leave to the modem, it keeps its present
                setting until it is next powered off.
              </p>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={save}
                disabled={saving || agcBad || !dirty}
                className="rounded-none font-mono text-[10px] uppercase tracking-[0.12em]"
              >
                {saving ? <Loader2 className="size-3 animate-spin" /> : null}
                apply to modem
              </Button>
            </div>
          </>
        )}
      </div>
    </section>
  );
}
