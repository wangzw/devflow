/**
 * Parses a strict RFC 3339 timestamp into milliseconds plus its literal input
 * text, or returns null for non-strings, malformed values and invalid calendar
 * dates.
 */
export function parseRfc3339(value) {
  if (typeof value !== "string") {
    return null;
  }
  const match = /^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2})(?::(\d{2})(?:\.(\d+))?)?(Z|z|[+-]\d{2}:?\d{2})$/.exec(
    value.trim(),
  );
  if (!match) {
    return null;
  }
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const hour = Number(match[4]);
  const minute = Number(match[5]);
  const second = match[6] === undefined ? 0 : Number(match[6]);
  const fraction = match[7] === undefined ? 0 : Number(`0.${match[7]}`);
  if (month < 1 || month > 12 || hour > 23 || minute > 59 || second > 59) {
    return null;
  }
  if (day < 1 || day > daysInMonth(year, month)) {
    return null;
  }
  const zone = match[8];
  let offsetMinutes = 0;
  if (zone !== "Z" && zone !== "z") {
    const sign = zone[0] === "-" ? -1 : 1;
    const digits = zone.slice(1).replace(":", "");
    const offsetHours = Number(digits.slice(0, 2));
    const offsetMins = Number(digits.slice(2, 4));
    if (offsetHours > 23 || offsetMins > 59) {
      return null;
    }
    offsetMinutes = sign * (offsetHours * 60 + offsetMins);
  }
  const date = new Date(0);
  date.setUTCFullYear(year, month - 1, day);
  date.setUTCHours(hour, minute, second, Math.floor(fraction * 1000));
  const ms = date.getTime() - offsetMinutes * 60000;
  if (!Number.isFinite(ms)) {
    return null;
  }
  return {
    ms,
    literal: `${match[1]}-${match[2]}-${match[3]} ${match[4]}:${match[5]}:${pad2(second)}`,
  };
}

/**
 * Formats an RFC 3339 timestamp in the browser's local time zone with an
 * explicit UTC offset label, or returns fallback when the value is invalid.
 */
export function formatLocalTime(value, fallback = "Time unknown") {
  const parsed = parseRfc3339(value);
  if (parsed === null) {
    return fallback;
  }
  const date = new Date(parsed.ms);
  if (Number.isNaN(date.getTime())) {
    return fallback;
  }
  return formatLocalDateTime(date);
}

function fastParseTime(value) {
  if (typeof value !== "string") {
    return null;
  }
  const text = value;
  const length = text.length;
  if (length < 20 || length > 35) {
    return null;
  }
  if (
    text.charCodeAt(4) !== 45 ||
    text.charCodeAt(7) !== 45 ||
    text.charCodeAt(10) !== 84 && text.charCodeAt(10) !== 116 ||
    text.charCodeAt(13) !== 58 ||
    text.charCodeAt(16) !== 58
  ) {
    return null;
  }
  const year = Number(text.slice(0, 4));
  const month = Number(text.slice(5, 7));
  const day = Number(text.slice(8, 10));
  const hour = Number(text.slice(11, 13));
  const minute = Number(text.slice(14, 16));
  const second = Number(text.slice(17, 19));
  if (
    year < 100 ||
    month < 1 ||
    month > 12 ||
    day < 1 ||
    day > daysInMonth(year, month) ||
    hour > 23 ||
    minute > 59 ||
    second > 59
  ) {
    return null;
  }
  let index = 19;
  if (text.charCodeAt(index) === 46) {
    const start = index + 1;
    index = start;
    while (index < length) {
      const code = text.charCodeAt(index);
      if (code < 48 || code > 57) {
        break;
      }
      index += 1;
    }
    if (index === start || index - start > 9) {
      return null;
    }
  }
  const zone = text.charAt(index);
  if (zone === "Z" || zone === "z") {
    if (index !== length - 1) {
      return null;
    }
  } else if (zone === "+" || zone === "-") {
    if (length - index !== 6 || text.charCodeAt(index + 3) !== 58) {
      return null;
    }
    const zoneHour = Number(text.slice(index + 1, index + 3));
    const zoneMinute = Number(text.slice(index + 4, index + 6));
    if (zoneHour > 23 || zoneMinute > 59) {
      return null;
    }
  } else {
    return null;
  }
  const ms = Date.parse(text);
  return Number.isFinite(ms) ? ms : null;
}

/**
 * Parses an RFC 3339 timestamp into milliseconds, returning NaN when invalid.
 */
export function parseTime(value) {
  const fast = fastParseTime(value);
  if (fast !== null) {
    return fast;
  }
  const parsed = parseRfc3339(value);
  return parsed === null ? Number.NaN : parsed.ms;
}

/**
 * Formats a timestamp or millisecond instant as local absolute time, or an
 * empty string when invalid.
 */
export function absTime(value) {
  const ms = typeof value === "number" ? value : parseTime(value);
  if (!Number.isFinite(ms)) {
    return "";
  }
  const date = new Date(ms);
  if (Number.isNaN(date.getTime())) {
    return "";
  }
  return formatLocalDateTime(date);
}

function formatLocalDateTime(date) {
  const offsetMinutes = -date.getTimezoneOffset();
  const sign = offsetMinutes < 0 ? "-" : "+";
  const absolute = Math.abs(offsetMinutes);
  const zone = `UTC${sign}${pad2(Math.floor(absolute / 60))}:${pad2(absolute % 60)}`;
  return `${String(date.getFullYear()).padStart(4, "0")}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())} ` +
    `${pad2(date.getHours())}:${pad2(date.getMinutes())}:${pad2(date.getSeconds())} ${zone}`;
}

/**
 * Formats a timestamp or millisecond instant as local HH:MM, or a dash when
 * invalid.
 */
export function clockTime(value) {
  const ms = typeof value === "number" ? value : parseTime(value);
  if (!Number.isFinite(ms)) {
    return "—";
  }
  const date = new Date(ms);
  if (Number.isNaN(date.getTime())) {
    return "—";
  }
  return `${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
}

/**
 * Formats a timestamp or millisecond instant as its browser local date.
 */
export function localDate(value) {
  const ms = typeof value === "number" ? value : parseTime(value);
  if (!Number.isFinite(ms)) {
    return "";
  }
  const date = new Date(ms);
  if (Number.isNaN(date.getTime())) {
    return "";
  }
  return `${String(date.getFullYear()).padStart(4, "0")}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}`;
}

function daysInMonth(year, month) {
  const date = new Date(0);
  date.setUTCFullYear(year, month, 0);
  date.setUTCHours(0, 0, 0, 0);
  return date.getUTCDate();
}

function pad2(value) {
  return String(value).padStart(2, "0");
}
