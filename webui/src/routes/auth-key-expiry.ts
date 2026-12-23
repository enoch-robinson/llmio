/** 选择某个本地日历日后，对应的有效期时刻是该日本地时间的最后一毫秒。 */
export function localEndOfDayIso(date: Date): string {
  const end = new Date(
    date.getFullYear(),
    date.getMonth(),
    date.getDate(),
    23,
    59,
    59,
    999,
  );
  return end.toISOString();
}

/** 列表统一显示到秒，避免只显示日期让人误以为零点即到期。 */
export function formatExpiryMoment(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString(undefined, {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}
