import { useState, type ReactNode } from "react";
import { Loader2, Plus, X } from "lucide-react";
import { toast } from "sonner";
import { TextField } from "@/components/ConfigFields";
import { SectionTitle } from "@/components/SectionTitle";
import { Button } from "@/components/ui/button";
import { configApi } from "@/lib/configApi";

// The name the browser would send for what was typed, so a pasted address or an accented name still matches; null when it isn't one.
function hostName(typed: string): string | null {
  const t = typed.trim();
  try {
    return new URL(t.includes("://") ? t : `http://${t}`).hostname.replace(/\.$/, "") || null;
  } catch {
    return null;
  }
}

// The site a page came from, as a browser compares it; null when it isn't one the server takes, which leaves out IPv6.
function siteOrigin(typed: string): string | null {
  const t = typed.trim();
  try {
    const u = new URL(t.includes("://") ? t : `http://${t}`);
    return /^https?:$/.test(u.protocol) && /^[a-z0-9._-]+$/.test(u.hostname) ? u.origin : null;
  } catch {
    return null;
  }
}

// The names the page may be opened by.
export function AllowedHostsSection({ saved }: { saved: string[] }) {
  return (
    <AddressListSection
      title="Web addresses"
      label="Add a name"
      placeholder="owl.example.com"
      saved={saved}
      parse={hostName}
      put={configApi.putAllowedHosts}
    >
      If you open OwlShack by your own domain name, such as through a proxy, add it here. IP addresses and local names,
      such as localhost or pi.local, always work. Any other name is refused, so a website can't pass itself off as your
      OwlShack.
    </AddressListSection>
  );
}

// The other sites that may show the page inside theirs.
export function EmbedSitesSection({ saved }: { saved: string[] }) {
  return (
    <AddressListSection
      title="Embedding"
      label="Add a site"
      placeholder="http://homeassistant.local:8123"
      saved={saved}
      parse={siteOrigin}
      put={configApi.putEmbedSites}
    >
      To show OwlShack inside another page, such as a Home Assistant dashboard, add that page's address here. Every
      other site is blocked, so a website can't hide OwlShack in its page and trick you into clicking it.
    </AddressListSection>
  );
}

interface AddressListProps {
  title: string;
  label: string;
  placeholder: string;
  saved: string[];
  // What to store for what was typed, or null when it isn't an address.
  parse: (typed: string) => string | null;
  put: (next: string[]) => Promise<unknown>;
  children: ReactNode;
}

// A list where each change is saved at once, apart from the page's Save.
function AddressListSection({ title, label, placeholder, saved, parse, put, children }: AddressListProps) {
  const [items, setItems] = useState(saved);
  const [draft, setDraft] = useState("");
  const [saving, setSaving] = useState(false);

  const item = parse(draft);
  const duplicate = item !== null && items.includes(item);
  const problem = draft.trim() === "" ? null : item === null ? "That is not a web address." : duplicate ? "Already in the list." : null;

  const save = async (next: string[], done: string) => {
    setSaving(true);
    try {
      await put(next);
      setItems(next);
      toast.success(done);
      return true;
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "The list was not changed");
      return false;
    } finally {
      setSaving(false);
    }
  };
  const add = async () => {
    if (item === null || duplicate || saving) return;
    if (await save([...items, item], `${item} added`)) setDraft("");
  };

  return (
    <section className="panel">
      <SectionTitle eyebrow="security" title={title} />
      <div className="space-y-4 p-4">
        <p className="max-w-prose font-mono text-[11px] leading-relaxed text-muted-foreground">
          {children}
        </p>
        {items.length > 0 && (
          <ul className="divide-y divide-border border border-border">
            {items.map((h) => (
              <li key={h} className="flex items-center justify-between gap-3 px-3 py-1.5">
                <span className="min-w-0 break-all font-mono text-sm">{h}</span>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  disabled={saving}
                  aria-label={`Remove ${h}`}
                  onClick={() => void save(items.filter((x) => x !== h), `${h} removed`)}
                  className="size-8 shrink-0 rounded-none"
                >
                  <X className="size-3.5" />
                </Button>
              </li>
            ))}
          </ul>
        )}
        <form
          className="flex flex-wrap items-start gap-3"
          onSubmit={(e) => {
            e.preventDefault();
            void add();
          }}
        >
          <div className="min-w-0 flex-1 basis-40 sm:max-w-sm">
            <TextField
              label={label}
              value={draft}
              onChange={setDraft}
              placeholder={placeholder}
              invalid={problem !== null}
              hint={problem ? <span className="text-destructive">{problem}</span> : "saved at once"}
            />
          </div>
          <Button
            type="submit"
            variant="outline"
            disabled={item === null || duplicate || saving}
            className="mt-5 h-9 rounded-none font-mono text-[11px] uppercase tracking-[0.12em]"
          >
            {saving ? <Loader2 className="size-3.5 animate-spin" /> : <Plus className="size-3.5" />}
            add
          </Button>
        </form>
      </div>
    </section>
  );
}
