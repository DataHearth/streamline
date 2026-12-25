import { m as i18n } from "./paraglide/messages.js";
import { getLocale } from "./paraglide/runtime.js";

// Bound to the app locale, not the browser's: a French UI in an English
// browser must not render English dates. Locale changes force a reload, so
// resolving once at module load is enough.
const locale = getLocale();

const dtf = new Intl.DateTimeFormat(locale, {
	dateStyle: "medium",
	timeStyle: "short",
});
const dateShort = new Intl.DateTimeFormat(locale, {
	month: "short",
	day: "numeric",
});
// Day, month, year — in that order in every locale. `dateStyle` would hand
// en-US "May 17, 2025"; the parts are reassembled so one reading order holds
// across the app rather than changing under the language.
const dateFull = new Intl.DateTimeFormat(locale, {
	day: "numeric",
	month: "short",
	year: "numeric",
});
const rtf = new Intl.RelativeTimeFormat(locale, { numeric: "auto" });
const rtfShort = new Intl.RelativeTimeFormat(locale, { numeric: "auto", style: "short" });
const weekday = new Intl.DateTimeFormat(locale, { weekday: "short" });

export function formatDateTime(iso: string | null | undefined): string {
	if (!iso) return "";
	// A day has no time of day to show: see parseDay.
	if (dayOf(iso)) return formatDate(iso);
	return dtf.format(new Date(iso));
}

// A day and month, with the year only when it is not the current one: "5 avr."
// alone reads as this April, so a pilot that aired in 2007 must say so.
export function formatDateShort(iso: string | null | undefined): string {
	if (!iso) return "";
	const t = parseDay(iso);
	if (Number.isNaN(t)) return "";
	if (new Date(t).getFullYear() !== new Date().getFullYear()) return formatDate(iso);
	return dateShort.format(new Date(t));
}

// A day with no time of day is a wall-clock fact, not an instant. It arrives
// two ways: as ten characters ("2022-08-08"), or as exactly UTC midnight
// ("2022-08-08T00:00:00Z"), which is how the API sends an air or release date
// its provider gave as a day. Read as an instant, either formats as the day
// before for every viewer west of UTC, and the second one shows a time of day
// nobody announced (01:00 in Paris, 20:00 the evening before in New York).
const UTC_MIDNIGHT = /^(\d{4}-\d{2}-\d{2})T00:00:00(?:\.0+)?Z$/;

// dayOf returns the "YYYY-MM-DD" of a value that is a day, undefined for one
// that carries a real time.
export function dayOf(iso: string): string | undefined {
	return iso.length === 10 ? iso : UTC_MIDNIGHT.exec(iso)?.[1];
}

// parseDay reads a day as local midnight of that day, and anything else as the
// instant it is.
export function parseDay(iso: string): number {
	const day = dayOf(iso);
	return Date.parse(day ? `${day}T00:00:00` : iso);
}

// A day, with its year, and no time of day — for dates that are facts about the
// title rather than about our copy of it (a release date, not an import).
export function formatDate(iso: string | null | undefined): string {
	if (!iso) return "";
	const t = parseDay(iso);
	if (Number.isNaN(t)) return "";
	const parts = dateFull.formatToParts(new Date(t));
	const part = (type: string) => parts.find((p) => p.type === type)?.value ?? "";
	// Reassembled rather than formatted: this drops the locale's own separators
	// (en-US's comma) along with its ordering.
	return `${part("day")} ${part("month")} ${part("year")}`.trim();
}

const MIN = 60_000;
const HR = 3_600_000;
const DAY = 86_400_000;
const MONTH = 30 * DAY;
const YEAR = 365 * DAY;

// One formatter per unit, so the number and its noun agree in the locale's own
// grammar ("1 year" / "2 years", "1 an" / "2 ans") rather than an English "s".
const unitFormat = {
	year: new Intl.NumberFormat(locale, { style: "unit", unit: "year", unitDisplay: "long" }),
	month: new Intl.NumberFormat(locale, { style: "unit", unit: "month", unitDisplay: "long" }),
	day: new Intl.NumberFormat(locale, { style: "unit", unit: "day", unitDisplay: "long" }),
};
// "narrow" joins with a plain space in both locales ("1 year 2 days",
// "1 an 2 jours"), the reading the hand-built English span always had.
const unitList = new Intl.ListFormat(locale, { type: "unit", style: "narrow" });

// The two largest non-zero units, so "1 year 2 days" keeps the days a
// year/month pairing would swallow. Years and months are nominal (365 / 30
// days) — close enough for a glanceable caption, and it never has to agree
// with the absolute date shown next to it.
function span(abs: number): string {
	const sub = abs % YEAR;
	const parts = (
		[
			["year", Math.floor(abs / YEAR)],
			["month", Math.floor(sub / MONTH)],
			["day", Math.floor((sub % MONTH) / DAY)],
		] as const
	)
		.filter(([, n]) => n > 0)
		.slice(0, 2)
		.map(([name, n]) => unitFormat[name].format(n));
	return unitList.format(parts);
}

// How many midnights, in the viewer's time zone, separate today from t: 0 today,
// -1 yesterday, 1 tomorrow. Rounded, since a day the clocks change on lasts 23
// or 25 hours.
function calendarDays(t: number): number {
	const midnight = (ms: number) => new Date(ms).setHours(0, 0, 0, 0);
	return Math.round((midnight(t) - midnight(Date.now())) / DAY);
}

export function formatRelative(iso: string | null | undefined): string {
	if (!iso) return "";
	const t = parseDay(iso);
	const diffMs = t - Date.now();
	const abs = Math.abs(diffMs);
	if (abs < MONTH) {
		// Days are counted on the calendar, never from the elapsed hours: "auto"
		// words them "yesterday" and "2 days ago" ("avant-hier"), and 39 hours is
		// either of the two depending on the time of day. A value that is itself a
		// day is always counted so: "in 10 hours" for tomorrow's episode would be
		// measuring to a midnight nobody announced.
		const days = calendarDays(t);
		// Zero past 24 hours is the 25-hour day the clocks go back on.
		if (dayOf(iso) || (abs >= DAY && days !== 0)) return rtf.format(days, "day");
		if (abs < HR) return rtf.format(Math.round(diffMs / MIN), "minute");
		return rtf.format(Math.round(diffMs / HR), "hour");
	}
	// Past a month, a single unit reads as noise ("5,066 days ago"), so build a
	// two-part span instead of leaning on Intl.RelativeTimeFormat. Which side of
	// the span "in" or "ago" goes is the language's call, hence a message.
	return diffMs < 0
		? i18n.relative_past({ span: span(abs) })
		: i18n.relative_future({ span: span(abs) });
}

// When something landed, short enough for a card caption: minutes, then hours
// while it is still today, "yesterday", the weekday inside the week, the day
// past it. Counted in calendar days, so last night at 23:00 is yesterday.
export function formatArrival(iso: string | null | undefined): string {
	if (!iso) return "";
	const t = new Date(iso).getTime();
	if (Number.isNaN(t)) return "";
	const diff = Math.max(0, Date.now() - t);
	if (diff < HR) return rtfShort.format(-Math.max(1, Math.round(diff / MIN)), "minute");
	const days = -calendarDays(t);
	if (days <= 0) return rtfShort.format(-Math.round(diff / HR), "hour");
	if (days === 1) return rtfShort.format(-1, "day");
	if (days < 7) return weekday.format(t);
	return dateShort.format(t);
}

const timeOnly = new Intl.DateTimeFormat(locale, { timeStyle: "short" });

// The time of day alone, for something that happened moments ago on this page.
export function formatTime(ms: number): string {
	return timeOnly.format(ms);
}
