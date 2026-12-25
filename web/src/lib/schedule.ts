import type { Automation } from "./api";
import { formatDateTime } from "./utils";
import { shared } from "@/locales/shared";

function intervalLabel(seconds: number, words: typeof shared) {
  if (seconds === 3600) return words.scheduleHourly;
  if (seconds % 3600 === 0) return words.scheduleHours(seconds / 3600);
  if (seconds % 60 === 0) return words.scheduleMinutes(seconds / 60);
  return words.scheduleSeconds(seconds);
}

function cronLabel(expression: string, words: typeof shared) {
  if (!expression.trim()) return "";
  const [minute, hour, day, month, weekday, ...rest] = expression.trim().split(/\s+/);
  if (!rest.length && month === "*") {
    if (hour === "*" && day === "*" && weekday === "*") {
      if (minute === "0") return words.scheduleHourly;
      if (minute === "*") return words.scheduleMinutes(1);
      const step = /^\*\/(\d+)$/.exec(minute);
      if (step && +step[1] > 0 && 60 % +step[1] === 0) return words.scheduleMinutes(+step[1]);
    }
    if (/^\d{1,2}$/.test(minute) && +minute < 60 && /^\d{1,2}$/.test(hour) && +hour < 24) {
      const time = `${hour.padStart(2, "0")}:${minute.padStart(2, "0")}`;
      if (day === "*" && weekday === "*") return words.scheduleDaily(time);
      const dayIndex = /^[0-6]$/.test(weekday) ? Number(weekday) : ["sun", "mon", "tue", "wed", "thu", "fri", "sat"].indexOf(weekday?.toLowerCase());
      if (day === "*" && dayIndex !== -1) return words.scheduleWeekly(words.scheduleWeekday[dayIndex], time);
      if (weekday === "*" && /^\d{1,2}$/.test(day) && +day >= 1 && +day <= 31) return words.scheduleMonthly(+day, time);
    }
  }
  return words.scheduleCustom(expression);
}

export function formatSchedule(task: Pick<Automation, "trigger" | "at" | "cron" | "everySeconds" | "messageFilters">, words = shared): string {
  switch (task.trigger) {
    case "cron": return cronLabel(task.cron ?? "", words);
    case "interval": return task.everySeconds && task.everySeconds > 0 ? intervalLabel(task.everySeconds, words) : "";
    case "manual": return words.scheduleManual;
    case "once": return formatDateTime(task.at) || words.scheduleOnce;
    case "event": return words.scheduleEvent;
    case "message": return task.messageFilters?.length ? words.scheduleFiltered : words.scheduleMessage;
  }
}
