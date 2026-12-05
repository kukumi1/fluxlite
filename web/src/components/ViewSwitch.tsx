import { useState } from "react";
import { LayoutGrid, List, Rows3 } from "lucide-react";
import { readPreference, writePreference } from "../lib/preferences";

/** How a management page lays out its items. */
export type LayoutView = "card" | "compact" | "list";

const OPTIONS = [
  { id: "card", label: "宽松卡片", icon: LayoutGrid },
  { id: "compact", label: "紧凑卡片", icon: Rows3 },
  { id: "list", label: "横向列表", icon: List },
] as const;

/** The page's layout, remembered in the browser under key. */
export function useLayoutView(key: string, fallback: LayoutView): [LayoutView, (next: LayoutView) => void] {
  const [view, setView] = useState<LayoutView>(() => {
    const saved = readPreference(key);
    return saved === "card" || saved === "compact" || saved === "list" ? saved : fallback;
  });
  function choose(next: LayoutView) {
    setView(next);
    writePreference(key, next);
  }
  return [view, choose];
}

export function ViewSwitch({ view, onChange }: { view: LayoutView; onChange: (next: LayoutView) => void }) {
  return (
    <div className="segmented" role="group" aria-label="视图">
      {OPTIONS.map(({ id, label, icon: Icon }) => (
        <button key={id} type="button" className={view === id ? "active" : ""} title={label} aria-label={label} aria-pressed={view === id} onClick={() => onChange(id)}>
          <Icon size={15} />
        </button>
      ))}
    </div>
  );
}
