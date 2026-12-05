import { useEffect, useLayoutEffect, useRef, useState } from "react";
import type { KeyboardEvent as ReactKeyboardEvent, RefObject, WheelEvent as ReactWheelEvent } from "react";
import { createPortal } from "react-dom";
import { CalendarDays, ChevronDown, ChevronLeft, ChevronRight, X } from "lucide-react";
import { addDays, addMonths, compareDays, formatDay, formatMoment, monthGrid, momentOf, parseMoment } from "../lib/calendar";
import type { Day, Moment } from "../lib/calendar";
import "./date-field.css";

const WEEKDAYS = ["一", "二", "三", "四", "五", "六", "日"];
const pad = (n: number) => String(n).padStart(2, "0");

export interface DatePreset {
  label: string;
  /** Whole months on from the current value, or from today when empty. */
  months: number;
}

interface DateFieldProps {
  /** "YYYY-MM-DD", or "YYYY-MM-DDTHH:mm" with withTime; "" when empty. */
  value: string;
  onChange: (value: string) => void;
  withTime?: boolean;
  /** Days before this "YYYY-MM-DD" cannot be picked. */
  min?: string;
  placeholder?: string;
  presets?: DatePreset[];
  "aria-label"?: string;
}

/** The panel's own date picker, in place of the browser's: Monday-first,
 *  in the panel's colours, and opened above the field when there is no room
 *  below, so it is never cut off by a dialog. */
export function DateField({ value, onChange, withTime = false, min, placeholder = "选择日期", presets, "aria-label": ariaLabel }: DateFieldProps) {
  const [open, setOpen] = useState(false);
  const wrapRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const current = parseMoment(value);
  const shown = current ? formatMoment(current, withTime).replace("T", " ") : "";

  function close(refocus: boolean) {
    setOpen(false);
    if (refocus) triggerRef.current?.focus();
  }

  return (
    <div className={`date-field${open ? " is-open" : ""}`} ref={wrapRef}>
      <button
        ref={triggerRef}
        type="button"
        className="date-field-trigger"
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-label={ariaLabel ? `${ariaLabel}${shown ? `：${shown}` : ""}` : undefined}
        onClick={() => setOpen((on) => !on)}
      >
        <CalendarDays size={15} aria-hidden />
        <span className={shown ? "date-field-value" : "date-field-placeholder"}>{shown || placeholder}</span>
      </button>
      {current && (
        <button type="button" className="date-field-clear" aria-label="清除日期" title="清除" onClick={() => onChange("")}>
          <X size={13} />
        </button>
      )}
      {open && (
        <DatePopover
          anchor={wrapRef}
          value={current}
          withTime={withTime}
          min={min ? parseMoment(min) : null}
          presets={presets}
          onChange={onChange}
          onClose={close}
        />
      )}
    </div>
  );
}

function DatePopover({ anchor, value, withTime, min, presets, onChange, onClose }: {
  anchor: RefObject<HTMLDivElement | null>;
  value: Moment | null;
  withTime: boolean;
  min: Day | null;
  presets?: DatePreset[];
  onChange: (value: string) => void;
  onClose: (refocus: boolean) => void;
}) {
  const now = momentOf(new Date());
  const [cursor, setCursor] = useState<Day>(() => value ?? now);
  const [months, setMonths] = useState(false);
  const [place, setPlace] = useState<{ top: number; left: number; up: boolean } | null>(null);
  const popRef = useRef<HTMLDivElement>(null);
  const moveFocus = useRef(true);

  useLayoutEffect(() => {
    function position() {
      const box = anchor.current?.getBoundingClientRect();
      const pop = popRef.current;
      if (!box || !pop) return;
      const gap = 8;
      const height = pop.offsetHeight;
      const width = pop.offsetWidth;
      const up = box.bottom + gap + height > window.innerHeight && box.top - gap - height > 0;
      const left = Math.max(8, Math.min(box.left, window.innerWidth - width - 8));
      setPlace({ top: up ? box.top - gap - height : box.bottom + gap, left, up });
    }
    position();
    window.addEventListener("resize", position);
    window.addEventListener("scroll", position, true);
    return () => {
      window.removeEventListener("resize", position);
      window.removeEventListener("scroll", position, true);
    };
  }, [anchor, months, withTime]);

  useEffect(() => {
    function outside(event: PointerEvent) {
      const target = event.target as Node;
      if (!popRef.current?.contains(target) && !anchor.current?.contains(target)) onClose(false);
    }
    document.addEventListener("pointerdown", outside);
    return () => document.removeEventListener("pointerdown", outside);
  }, [anchor, onClose]);

  // The dialog underneath closes on Escape too, from a listener on window;
  // caught on the way down, the key closes only the picker, wherever focus is.
  useEffect(() => {
    function escape(event: KeyboardEvent) {
      if (event.key !== "Escape") return;
      event.stopPropagation();
      event.preventDefault();
      if (months) setMonths(false);
      else onClose(true);
    }
    document.addEventListener("keydown", escape, true);
    return () => document.removeEventListener("keydown", escape, true);
  }, [months, onClose]);

  // Keyboard moves a cursor across the days; the focused button follows it,
  // once the picker is placed and can take focus.
  const placed = place !== null;
  useEffect(() => {
    if (!placed || !moveFocus.current || months) return;
    popRef.current?.querySelector<HTMLButtonElement>(`[data-day="${formatDay(cursor)}"]`)?.focus();
  }, [cursor, months, placed]);

  const time = value ?? now;
  function commit(day: Day, close: boolean) {
    onChange(formatMoment({ ...day, hour: time.hour, minute: time.minute }, withTime));
    if (close) onClose(true);
  }
  function setTime(hour: number, minute: number) {
    onChange(formatMoment({ ...(value ?? now), hour, minute }, true));
  }
  const blocked = (d: Day) => !!min && compareDays(d, min) < 0;

  function onGridKey(event: ReactKeyboardEvent) {
    const steps: Record<string, () => Day> = {
      ArrowLeft: () => addDays(cursor, -1),
      ArrowRight: () => addDays(cursor, 1),
      ArrowUp: () => addDays(cursor, -7),
      ArrowDown: () => addDays(cursor, 7),
      PageUp: () => addMonths(cursor, event.shiftKey ? -12 : -1),
      PageDown: () => addMonths(cursor, event.shiftKey ? 12 : 1),
    };
    const step = steps[event.key];
    if (!step) return;
    event.preventDefault();
    moveFocus.current = true;
    setCursor(step());
  }

  function shiftMonth(by: number) {
    moveFocus.current = false;
    setCursor((d) => addMonths(d, by));
  }

  const today: Day = now;
  const grid = monthGrid(cursor.year, cursor.month);
  const base = value ?? now;

  return createPortal(
    <div
      ref={popRef}
      className={`date-pop${place?.up ? " is-up" : ""}`}
      role="dialog"
      aria-label="选择日期"
      style={place ? { top: place.top, left: place.left } : { visibility: "hidden", top: 0, left: 0 }}
    >
      <header className="date-pop-head">
        <button type="button" className="date-pop-title" aria-expanded={months} onClick={() => setMonths((on) => !on)}>
          {months ? `${cursor.year} 年` : `${cursor.year} 年 ${cursor.month} 月`}
          <ChevronDown size={14} aria-hidden />
        </button>
        <div className="date-pop-nav">
          <button type="button" aria-label={months ? "上一年" : "上个月"} onClick={() => shiftMonth(months ? -12 : -1)}><ChevronLeft size={16} /></button>
          <button type="button" aria-label={months ? "下一年" : "下个月"} onClick={() => shiftMonth(months ? 12 : 1)}><ChevronRight size={16} /></button>
        </div>
      </header>

      {months ? (
        <div className="date-pop-months" role="group" aria-label={`${cursor.year} 年的月份`}>
          {Array.from({ length: 12 }, (_, i) => i + 1).map((month) => {
            const isCurrent = value?.year === cursor.year && value.month === month;
            const isToday = today.year === cursor.year && today.month === month;
            return (
              <button key={month} type="button"
                className={`${isCurrent ? "is-selected" : ""}${isToday ? " is-today" : ""}`}
                onClick={() => { moveFocus.current = true; setCursor({ ...cursor, month, day: Math.min(cursor.day, 28) }); setMonths(false); }}>
                {month} 月
              </button>
            );
          })}
        </div>
      ) : (
        <div className="date-pop-days" role="grid" aria-label={`${cursor.year} 年 ${cursor.month} 月`} onKeyDown={onGridKey}>
          {WEEKDAYS.map((w) => <span key={w} className="date-pop-weekday" aria-hidden>{w}</span>)}
          {grid.map((cell) => {
            const key = formatDay(cell);
            const selected = !!value && compareDays(cell, value) === 0;
            const isToday = compareDays(cell, today) === 0;
            const focusable = compareDays(cell, cursor) === 0;
            return (
              <button
                key={key}
                type="button"
                data-day={key}
                tabIndex={focusable ? 0 : -1}
                disabled={blocked(cell)}
                aria-pressed={selected}
                aria-current={isToday ? "date" : undefined}
                aria-label={`${cell.year} 年 ${cell.month} 月 ${cell.day} 日`}
                className={`date-pop-day${cell.inMonth ? "" : " is-outside"}${selected ? " is-selected" : ""}${isToday ? " is-today" : ""}`}
                onClick={() => { setCursor(cell); commit(cell, !withTime); }}
              >
                {cell.day}
              </button>
            );
          })}
        </div>
      )}

      {withTime && !months && (
        <div className="date-pop-time">
          <span>时间</span>
          <TimeUnit label="时" value={time.hour} max={23} step={1} onChange={(hour) => setTime(hour, time.minute)} />
          <b aria-hidden>:</b>
          <TimeUnit label="分" value={time.minute} max={59} step={5} onChange={(minute) => setTime(time.hour, minute)} />
          <div className="date-pop-time-quick">
            {[[0, 0], [12, 0], [23, 59]].map(([h, m]) => (
              <button key={`${h}:${m}`} type="button" className={time.hour === h && time.minute === m ? "active" : ""} onClick={() => setTime(h, m)}>
                {pad(h)}:{pad(m)}
              </button>
            ))}
          </div>
        </div>
      )}

      <footer className="date-pop-foot">
        <button type="button" className="date-pop-link" onClick={() => { onChange(""); onClose(true); }}>清除</button>
        <div className="date-pop-presets">
          {presets?.map((preset) => (
            <button key={preset.label} type="button" onClick={() => {
              const next = addMonths(base, preset.months);
              if (!blocked(next)) { setCursor(next); commit(next, !withTime); }
            }}>
              {preset.label}
            </button>
          ))}
          <button type="button" disabled={blocked(today)} onClick={() => { setCursor(today); commit(today, !withTime); }}>今天</button>
        </div>
        {withTime && <button type="button" className="btn sm primary" onClick={() => onClose(true)}>完成</button>}
      </footer>
    </div>,
    document.body,
  );
}

/** Hours or minutes: typed, or stepped with the arrow keys and the wheel. */
function TimeUnit({ label, value, max, step, onChange }: { label: string; value: number; max: number; step: number; onChange: (value: number) => void }) {
  const [draft, setDraft] = useState<string | null>(null);
  const wrap = (n: number) => ((n % (max + 1)) + max + 1) % (max + 1);
  const nudge = (by: number) => onChange(wrap(by > 0 ? Math.floor(value / step) * step + step : Math.ceil(value / step) * step - step));

  function onKey(event: ReactKeyboardEvent<HTMLInputElement>) {
    if (event.key === "ArrowUp" || event.key === "ArrowDown") {
      event.preventDefault();
      nudge(event.key === "ArrowUp" ? 1 : -1);
    }
  }
  function onWheel(event: ReactWheelEvent<HTMLInputElement>) {
    if (document.activeElement !== event.currentTarget) return;
    nudge(event.deltaY < 0 ? 1 : -1);
  }
  function settle() {
    if (draft !== null) {
      const n = Number(draft);
      if (draft !== "" && Number.isInteger(n) && n >= 0 && n <= max) onChange(n);
      setDraft(null);
    }
  }

  return (
    <input
      className="date-pop-unit"
      inputMode="numeric"
      maxLength={2}
      aria-label={label}
      value={draft ?? pad(value)}
      onFocus={(event) => event.currentTarget.select()}
      onChange={(event) => setDraft(event.target.value.replace(/\D/g, ""))}
      onBlur={settle}
      onKeyDown={(event) => { if (event.key === "Enter") { event.preventDefault(); settle(); } else onKey(event); }}
      onWheel={onWheel}
    />
  );
}
