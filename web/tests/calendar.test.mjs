import test from "node:test";
import assert from "node:assert/strict";
import { addDays, addMonths, daysInMonth, formatMoment, monthGrid, parseMoment } from "../src/lib/calendar.ts";

test("reads and writes the values the date fields hold", () => {
  assert.deepEqual(parseMoment("2027-09-24"), { year: 2027, month: 9, day: 24, hour: 0, minute: 0 });
  assert.deepEqual(parseMoment("2027-09-24T14:30"), { year: 2027, month: 9, day: 24, hour: 14, minute: 30 });
  assert.equal(parseMoment(""), null);
  assert.equal(parseMoment("2027-02-29"), null, "not a leap year");
  assert.notEqual(parseMoment("2028-02-29"), null);
  assert.equal(parseMoment("2027-13-01"), null);
  assert.equal(formatMoment({ year: 2027, month: 1, day: 4, hour: 9, minute: 5 }, true), "2027-01-04T09:05");
  assert.equal(formatMoment({ year: 2027, month: 1, day: 4, hour: 9, minute: 5 }, false), "2027-01-04");
});

test("months on keep to the end of a shorter month and cross years", () => {
  assert.deepEqual(addMonths({ year: 2027, month: 1, day: 31 }, 1), { year: 2027, month: 2, day: 28 });
  assert.deepEqual(addMonths({ year: 2028, month: 1, day: 31 }, 1), { year: 2028, month: 2, day: 29 });
  assert.deepEqual(addMonths({ year: 2026, month: 12, day: 2 }, 1), { year: 2027, month: 1, day: 2 });
  assert.deepEqual(addMonths({ year: 2027, month: 1, day: 15 }, -1), { year: 2026, month: 12, day: 15 });
  assert.deepEqual(addMonths({ year: 2026, month: 9, day: 24 }, 12), { year: 2027, month: 9, day: 24 });
  assert.deepEqual(addDays({ year: 2026, month: 12, day: 31 }, 1), { year: 2027, month: 1, day: 1 });
  assert.equal(daysInMonth(2027, 2), 28);
});

test("a month's grid is six weeks starting on Monday", () => {
  const grid = monthGrid(2027, 9);
  assert.equal(grid.length, 42);
  // 2027-09-01 is a Wednesday: Monday Aug 30 and Tuesday Aug 31 lead.
  assert.deepEqual(grid.slice(0, 3).map((c) => [c.month, c.day, c.inMonth]), [[8, 30, false], [8, 31, false], [9, 1, true]]);
  assert.equal(grid.filter((c) => c.inMonth).length, 30);
  // 2026-06-01 is a Monday: nothing leads.
  assert.deepEqual([monthGrid(2026, 6)[0].month, monthGrid(2026, 6)[0].day], [6, 1]);
});
