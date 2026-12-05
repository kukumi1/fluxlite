/** A calendar day, month counted from 1. */
export interface Day {
  year: number;
  month: number;
  day: number;
}

/** A day and, for fields that carry one, a time of day. */
export interface Moment extends Day {
  hour: number;
  minute: number;
}

export interface Cell extends Day {
  inMonth: boolean;
}

const pad = (n: number) => String(n).padStart(2, "0");

export function daysInMonth(year: number, month: number): number {
  return new Date(Date.UTC(year, month, 0)).getUTCDate();
}

/** Reads the value of a date field: "2027-09-24" or "2027-09-24T14:30". */
export function parseMoment(value: string): Moment | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})(?:T(\d{2}):(\d{2}))?/.exec(value.trim());
  if (!m) return null;
  const [year, month, day, hour, minute] = [m[1], m[2], m[3], m[4] ?? "0", m[5] ?? "0"].map(Number);
  if (month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month) || hour > 23 || minute > 59) return null;
  return { year, month, day, hour, minute };
}

export function formatDay(d: Day): string {
  return `${d.year}-${pad(d.month)}-${pad(d.day)}`;
}

export function formatMoment(m: Moment, withTime: boolean): string {
  return withTime ? `${formatDay(m)}T${pad(m.hour)}:${pad(m.minute)}` : formatDay(m);
}

export function momentOf(date: Date): Moment {
  return { year: date.getFullYear(), month: date.getMonth() + 1, day: date.getDate(), hour: date.getHours(), minute: date.getMinutes() };
}

/** Orders two days: negative when a comes first. */
export function compareDays(a: Day, b: Day): number {
  return a.year - b.year || a.month - b.month || a.day - b.day;
}

/** Whole months on, kept to the last day of a shorter month: Jan 31 and a
 *  month is Feb 28, not Mar 3. */
export function addMonths<T extends Day>(d: T, months: number): T {
  const index = d.year * 12 + (d.month - 1) + months;
  const year = Math.floor(index / 12);
  const month = index - year * 12 + 1;
  return { ...d, year, month, day: Math.min(d.day, daysInMonth(year, month)) };
}

export function addDays<T extends Day>(d: T, days: number): T {
  const t = new Date(Date.UTC(d.year, d.month - 1, d.day + days));
  return { ...d, year: t.getUTCFullYear(), month: t.getUTCMonth() + 1, day: t.getUTCDate() };
}

/** Six weeks, Monday first, covering the month with its neighbours' days. */
export function monthGrid(year: number, month: number): Cell[] {
  const first = new Date(Date.UTC(year, month - 1, 1)).getUTCDay();
  const lead = (first + 6) % 7;
  const start = addDays({ year, month, day: 1 }, -lead);
  return Array.from({ length: 42 }, (_, i) => {
    const d = addDays(start, i);
    return { ...d, inMonth: d.month === month && d.year === year };
  });
}
