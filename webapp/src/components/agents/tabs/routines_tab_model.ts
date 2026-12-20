// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import timezones, {type Timezone} from 'timezones.json';

import {Routine, RoutineInput} from '@/types';

export type FormFields = RoutineInput & {enabled: boolean};

export type FieldErrors = {
    title?: string;
    prompt?: string;
    time_of_day?: string;
    timezone?: string;
    days_of_week?: string;
};

export type WorkingItem = {
    key: string;
    serverId?: string;
    updatedAt?: number;
    nextRunAt?: number;
    deleted: boolean;
    fields: FormFields;
};

export const WEEKDAYS = [
    {bit: 2, labelId: 'mon'},
    {bit: 4, labelId: 'tue'},
    {bit: 8, labelId: 'wed'},
    {bit: 16, labelId: 'thu'},
    {bit: 32, labelId: 'fri'},
    {bit: 64, labelId: 'sat'},
    {bit: 1, labelId: 'sun'},
] as const;

/** Matches routines.Weekdays / Weekend / EveryDay on the server. */
export const DAYS_WEEKDAYS = 62;
export const DAYS_WEEKEND = 65;
export const DAYS_EVERY_DAY = 127;

type FormatMessage = (
    descriptor: {defaultMessage: string},
    values?: Record<string, string>,
) => string;

/** Matches routines.Validate / timeOfDayRegex on the server. */
const TIME_OF_DAY_RE = /^([01]\d|2[0-3]):([0-5]\d)$/;
const TIME_12H_RE = /^(\d{1,2}):([0-5]\d)\s*([AaPp][Mm])$/;

/** Mattermost display_settings preference key for 24-hour clock. */
export const MILITARY_TIME_PREF_KEY = 'display_settings--use_military_time';

let draftKeyCounter = 0;
export const nextDraftKey = () => {
    draftKeyCounter += 1;
    return `draft-${Date.now()}-${draftKeyCounter}`;
};

export const RECURRENCE_ONCE = 'once';
export const RECURRENCE_DAILY = 'daily';
export const RECURRENCE_WEEKLY = 'weekly';
export const RECURRENCE_MONTHLY = 'monthly';
export const RECURRENCE_YEARLY = 'yearly';
export const RECURRENCE_WEEKDAYS = 'weekdays';
export const RECURRENCE_CUSTOM = 'custom';

export const emptyForm = (deliveryUserId: string, timezone: string): FormFields => ({
    title: '',
    prompt: '',
    days_of_week: DAYS_WEEKDAYS,
    time_of_day: '09:00',
    timezone: timezone || 'UTC',
    is_recurring: true,
    recurrence: RECURRENCE_WEEKDAYS,
    recurrence_interval: 1,
    month_week: 0,
    month_day: 0,
    month: 0,
    enabled: false, // Enable from the list Switch after save — not on create/edit form.
    delivery_mode: 'dm',
    delivery_user_id: deliveryUserId,
    skill_ids: [],
});

const inferredRecurrence = (r: Routine): string => {
    if (r.recurrence) {
        return r.recurrence;
    }
    if (!r.is_recurring) {
        return RECURRENCE_ONCE;
    }
    if (r.days_of_week === DAYS_WEEKDAYS) {
        return RECURRENCE_WEEKDAYS;
    }
    return RECURRENCE_WEEKLY;
};

export const routineToFields = (r: Routine, fallbackUserId: string): FormFields => ({
    title: r.title,
    prompt: r.prompt,
    days_of_week: r.days_of_week,
    time_of_day: r.time_of_day,
    timezone: r.timezone,
    is_recurring: r.is_recurring,
    recurrence: inferredRecurrence(r),
    recurrence_interval: r.recurrence_interval || 1,
    month_week: r.month_week || 0,
    month_day: r.month_day || 0,
    month: r.month || 0,
    enabled: r.enabled,
    delivery_mode: r.delivery_mode || 'dm',
    delivery_user_id: r.delivery_user_id || fallbackUserId,
    skill_ids: r.skill_ids ?? [],
});

/** Weekday bit for "today" in the given IANA timezone (Sunday=1 … Saturday=64). */
export const todayWeekdayBit = (timezone: string): number => {
    try {
        const weekday = new Intl.DateTimeFormat('en-US', {timeZone: timezone || 'UTC', weekday: 'short'}).
            format(new Date());
        const map: Record<string, number> = {Sun: 1, Mon: 2, Tue: 4, Wed: 8, Thu: 16, Fri: 32, Sat: 64};
        return map[weekday] ?? 2;
    } catch {
        return 2;
    }
};

/** 1–4 or -1 (last) for today's date in the timezone. */
export const todayMonthWeek = (timezone: string): number => {
    try {
        const day = Number(new Intl.DateTimeFormat('en-US', {timeZone: timezone || 'UTC', day: 'numeric'}).format(new Date()));
        const nth = Math.floor((day - 1) / 7) + 1;
        return nth > 4 ? -1 : nth;
    } catch {
        return 1;
    }
};

export const todayMonthAndDay = (timezone: string): {month: number; day: number} => {
    try {
        const parts = new Intl.DateTimeFormat('en-US', {
            timeZone: timezone || 'UTC',
            month: 'numeric',
            day: 'numeric',
        }).formatToParts(new Date());
        const month = Number(parts.find((p) => p.type === 'month')?.value || '1');
        const day = Number(parts.find((p) => p.type === 'day')?.value || '1');
        return {month, day};
    } catch {
        return {month: 1, day: 1};
    }
};

/**
 * Normalize a time string to HH:MM for the server.
 * Accepts H:MM / HH:MM (24h) and H:MM AM/PM (12h).
 */
export const normalizeTimeOfDay = (raw: string): string | null => {
    const trimmed = raw.trim();
    const twelve = trimmed.match(TIME_12H_RE);
    if (twelve) {
        let hour = Number(twelve[1]);
        const minute = twelve[2];
        const meridiem = twelve[3].toUpperCase();
        if (hour < 1 || hour > 12) {
            return null;
        }
        if (meridiem === 'AM') {
            hour = hour === 12 ? 0 : hour;
        } else {
            hour = hour === 12 ? 12 : hour + 12;
        }
        return `${String(hour).padStart(2, '0')}:${minute}`;
    }
    const padded = trimmed.match(/^(\d{1,2}):([0-5]\d)$/);
    if (!padded) {
        return null;
    }
    const hour = Number(padded[1]);
    if (hour > 23) {
        return null;
    }
    return `${String(hour).padStart(2, '0')}:${padded[2]}`;
};

export const isValidTimeOfDay = (raw: string): boolean => TIME_OF_DAY_RE.test(raw.trim()) || normalizeTimeOfDay(raw) !== null;

export type Meridiem = 'am' | 'pm';

/** AM/PM for a stored HH:MM (defaults to am when unparseable). */
export const getMeridiem = (raw: string): Meridiem => {
    const hhmm = normalizeTimeOfDay(raw);
    if (!hhmm) {
        return 'am';
    }
    return Number(hhmm.slice(0, 2)) >= 12 ? 'pm' : 'am';
};

/** Flip a HH:MM value between AM and PM; keeps minutes. Falls back to 09:00. */
export const applyMeridiem = (raw: string, meridiem: Meridiem): string => {
    const hhmm = normalizeTimeOfDay(raw) ?? '09:00';
    let hour = Number(hhmm.slice(0, 2));
    const minute = hhmm.slice(3);
    const isPM = hour >= 12;
    if (meridiem === 'pm' && !isPM) {
        hour += 12;
    } else if (meridiem === 'am' && isPM) {
        hour = hour === 12 ? 0 : hour - 12;
    }
    return `${String(hour).padStart(2, '0')}:${minute}`;
};

/** Format a stored HH:MM (or parseable) time for the viewer's clock preference. */
export const formatTimeOfDay = (raw: string, useMilitaryTime: boolean): string => {
    const hhmm = normalizeTimeOfDay(raw);
    if (!hhmm) {
        return raw.trim();
    }
    if (useMilitaryTime) {
        return hhmm;
    }
    const hour24 = Number(hhmm.slice(0, 2));
    const minute = hhmm.slice(3);
    const meridiem = hour24 >= 12 ? 'PM' : 'AM';
    const hour12 = hour24 % 12 === 0 ? 12 : hour24 % 12;
    return `${hour12}:${minute} ${meridiem}`;
};

/**
 * Value shown in the composite time field (no AM/PM text — that lives in the
 * SegmentedControl). Military: HH:MM. 12-hour: H:MM.
 */
export const formatTimeFieldValue = (raw: string, useMilitaryTime: boolean): string => {
    const hhmm = normalizeTimeOfDay(raw);
    if (!hhmm) {
        return raw.trim();
    }
    if (useMilitaryTime) {
        return hhmm;
    }
    const hour24 = Number(hhmm.slice(0, 2));
    const minute = hhmm.slice(3);
    const hour12 = hour24 % 12 === 0 ? 12 : hour24 % 12;
    return `${hour12}:${minute}`;
};

/**
 * Parse the composite time field into stored HH:MM. In 12-hour mode the
 * meridiem comes from the SegmentedControl, not the typed text.
 */
export const parseTimeFieldValue = (
    typed: string,
    useMilitaryTime: boolean,
    meridiem: Meridiem,
): string | null => {
    const trimmed = typed.trim();
    if (useMilitaryTime) {
        return normalizeTimeOfDay(trimmed);
    }
    const match = trimmed.match(/^(\d{1,2}):([0-5]\d)$/);
    if (!match) {
        return null;
    }
    let hour = Number(match[1]);
    if (hour < 1 || hour > 12) {
        return null;
    }
    if (meridiem === 'am') {
        hour = hour === 12 ? 0 : hour;
    } else {
        hour = hour === 12 ? 12 : hour + 12;
    }
    return `${String(hour).padStart(2, '0')}:${match[2]}`;
};

/** Day mask → short label for the list row schedule summary. */
export const formatDaysOfWeekLabel = (
    daysOfWeek: number,
    formatMessage: FormatMessage,
    dayLabels: Record<(typeof WEEKDAYS)[number]['labelId'], string>,
): string => {
    if (daysOfWeek === DAYS_EVERY_DAY) {
        return formatMessage({defaultMessage: 'Every day'});
    }
    if (daysOfWeek === DAYS_WEEKDAYS) {
        return formatMessage({defaultMessage: 'Weekdays'});
    }
    if (daysOfWeek === DAYS_WEEKEND) {
        return formatMessage({defaultMessage: 'Weekends'});
    }
    const parts = WEEKDAYS.
        filter((d) => (daysOfWeek & d.bit) !== 0).
        map((d) => dayLabels[d.labelId]);
    return parts.join(', ');
};

/** First set weekday bit in Mon→Sun order; 0 when empty. */
export const firstWeekdayBit = (daysOfWeek: number): number => {
    for (const d of WEEKDAYS) {
        if ((daysOfWeek & d.bit) !== 0) {
            return d.bit;
        }
    }
    return 0;
};

export const formatMonthWeekOrdinal = (monthWeek: number, formatMessage: FormatMessage): string => {
    switch (monthWeek) {
    case 1:
        return formatMessage({defaultMessage: 'first'});
    case 2:
        return formatMessage({defaultMessage: 'second'});
    case 3:
        return formatMessage({defaultMessage: 'third'});
    case 4:
        return formatMessage({defaultMessage: 'fourth'});
    case -1:
        return formatMessage({defaultMessage: 'last'});
    default:
        return String(monthWeek);
    }
};

/** Apply a GCal-style Repeat preset onto form fields (uses "today" in the Routine timezone). */
export const applyRecurrencePreset = (fields: FormFields, recurrence: string): FormFields => {
    const tz = fields.timezone || 'UTC';
    const todayBit = todayWeekdayBit(tz);
    switch (recurrence) {
    case RECURRENCE_ONCE:
        return {
            ...fields,
            recurrence,
            is_recurring: false,
            days_of_week: todayBit,
            recurrence_interval: 1,
            month_week: 0,
            month_day: 0,
            month: 0,
        };
    case RECURRENCE_DAILY:
        return {
            ...fields,
            recurrence,
            is_recurring: true,
            days_of_week: DAYS_EVERY_DAY,
            recurrence_interval: 1,
            month_week: 0,
            month_day: 0,
            month: 0,
        };
    case RECURRENCE_WEEKLY:
        return {
            ...fields,
            recurrence,
            is_recurring: true,
            days_of_week: todayBit,
            recurrence_interval: 1,
            month_week: 0,
            month_day: 0,
            month: 0,
        };
    case RECURRENCE_MONTHLY:
        return {
            ...fields,
            recurrence,
            is_recurring: true,
            days_of_week: todayBit,
            month_week: todayMonthWeek(tz),
            recurrence_interval: 1,
            month_day: 0,
            month: 0,
        };
    case RECURRENCE_YEARLY: {
        const {month, day} = todayMonthAndDay(tz);
        return {
            ...fields,
            recurrence,
            is_recurring: true,
            days_of_week: todayBit,
            month,
            month_day: day,
            month_week: 0,
            recurrence_interval: 1,
        };
    }
    case RECURRENCE_WEEKDAYS:
        return {
            ...fields,
            recurrence,
            is_recurring: true,
            days_of_week: DAYS_WEEKDAYS,
            recurrence_interval: 1,
            month_week: 0,
            month_day: 0,
            month: 0,
        };
    case RECURRENCE_CUSTOM:
        return {
            ...fields,
            recurrence,
            is_recurring: true,
            days_of_week: fields.days_of_week || todayBit,
            recurrence_interval: Math.max(1, fields.recurrence_interval || 1),
        };
    default:
        return {...fields, recurrence};
    }
};

/** e.g. "Weekdays at 2:56 PM America/Toronto" for the Routine list title row. */
export const formatScheduleSummary = (
    daysOfWeek: number,
    timeOfDay: string,
    timezone: string,
    useMilitaryTime: boolean,
    formatMessage: FormatMessage,
    dayLabels: Record<(typeof WEEKDAYS)[number]['labelId'], string>,
    recurrence = RECURRENCE_WEEKLY,
    monthWeek = 0,
): string => {
    const time = formatTimeOfDay(timeOfDay, useMilitaryTime);
    const tz = timezone.trim();
    const dayBit = firstWeekdayBit(daysOfWeek);
    const dayEntry = WEEKDAYS.find((d) => d.bit === dayBit);
    const dayName = dayEntry ? dayLabels[dayEntry.labelId] : '';
    let days: string;
    switch (recurrence) {
    case RECURRENCE_ONCE:
        days = formatMessage({defaultMessage: 'Does not repeat'});
        break;
    case RECURRENCE_DAILY:
        days = formatMessage({defaultMessage: 'Daily'});
        break;
    case RECURRENCE_WEEKLY:
        days = dayName ?
            formatMessage({defaultMessage: 'Weekly on {day}'}, {day: dayName}) :
            formatMessage({defaultMessage: 'Weekly'});
        break;
    case RECURRENCE_WEEKDAYS:
        days = formatMessage({defaultMessage: 'Weekdays'});
        break;
    case RECURRENCE_MONTHLY:
        days = dayName && monthWeek ?
            formatMessage(
                {defaultMessage: 'Monthly on the {nth} {day}'},
                {nth: formatMonthWeekOrdinal(monthWeek, formatMessage), day: dayName},
            ) :
            formatMessage({defaultMessage: 'Monthly'});
        break;
    case RECURRENCE_YEARLY:
        days = formatMessage({defaultMessage: 'Annually'});
        break;
    case RECURRENCE_CUSTOM:
        days = formatDaysOfWeekLabel(daysOfWeek, formatMessage, dayLabels);
        break;
    default:
        days = formatDaysOfWeekLabel(daysOfWeek, formatMessage, dayLabels);
    }
    return formatMessage(
        {defaultMessage: '{days} at {time} {timezone}'},
        {days, time, timezone: tz},
    );
};

/** IANA timezone check used by the browser (same acceptance bar as time.LoadLocation for common zones). */
export const isValidTimezone = (raw: string): boolean => {
    const tz = raw.trim();
    if (!tz) {
        return false;
    }
    try {
        // Locale is irrelevant; constructing with timeZone throws for unknown IANA ids.
        // eslint-disable-next-line no-new -- side effect is the throw-on-invalid check
        new Intl.DateTimeFormat('en', {timeZone: tz});
        return true;
    } catch {
        return false;
    }
};

/**
 * Mattermost Display → Timezone options from `timezones.json`
 * (same package and option mapping as manage_timezones).
 */
export const listTimezoneOptions = (
    currentValue?: string,
    zones: Timezone[] = timezones,
): Array<{value: string; label: string}> => {
    let index = 0;
    let previousTimezone: Timezone | undefined;

    const options = zones.map((timeObject) => {
        if (timeObject.utc[index] === previousTimezone?.utc[index]) {
            index += 1;
        } else {
            // Consecutive rows rarely share the same utc[0]; rotate when they do.
            // https://github.com/mattermost/mattermost/pull/29290#issuecomment-2478492626
            index = index === 0 ? index : 0;
        }
        previousTimezone = timeObject;
        return {
            value: timeObject.utc[index],
            label: timeObject.text,
        };
    });

    const current = currentValue?.trim();
    if (current && !options.some((opt) => opt.value === current)) {
        options.unshift({value: current, label: current});
    }
    return options;
};

export const toInput = (fields: FormFields, updatedAt?: number): RoutineInput => {
    const normalizedTime = normalizeTimeOfDay(fields.time_of_day) ?? fields.time_of_day.trim();
    const recurrence = fields.recurrence || RECURRENCE_WEEKLY;
    return {
        title: fields.title.trim(),
        prompt: fields.prompt.trim(),
        days_of_week: fields.days_of_week,
        time_of_day: normalizedTime,
        timezone: fields.timezone.trim(),
        is_recurring: recurrence !== RECURRENCE_ONCE,
        recurrence,
        recurrence_interval: Math.max(1, fields.recurrence_interval || 1),
        month_week: fields.month_week || 0,
        month_day: fields.month_day || 0,
        month: fields.month || 0,
        enabled: fields.enabled,
        delivery_mode: fields.delivery_mode || 'dm',
        delivery_user_id: fields.delivery_user_id,
        skill_ids: fields.skill_ids ?? [],
        ...(typeof updatedAt === 'number' ? {updated_at: updatedAt} : {}),
    };
};

export const serializeItems = (items: WorkingItem[]): string => JSON.stringify(
    items.
        filter((item) => (item.deleted ? Boolean(item.serverId) : true)).
        map((item) => ({
            key: item.key,
            serverId: item.serverId ?? null,
            deleted: item.deleted,
            fields: {
                title: item.fields.title,
                prompt: item.fields.prompt,
                days_of_week: item.fields.days_of_week,
                time_of_day: item.fields.time_of_day,
                timezone: item.fields.timezone,
                is_recurring: item.fields.is_recurring,
                recurrence: item.fields.recurrence,
                recurrence_interval: item.fields.recurrence_interval,
                month_week: item.fields.month_week,
                month_day: item.fields.month_day,
                month: item.fields.month,
                enabled: item.fields.enabled,
                delivery_mode: item.fields.delivery_mode,
                delivery_user_id: item.fields.delivery_user_id,
                skill_ids: item.fields.skill_ids ?? [],
            },
        })).
        sort((a, b) => a.key.localeCompare(b.key)),
);

export const fieldsEqual = (a: FormFields, b: FormFields): boolean => (
    a.title === b.title &&
    a.prompt === b.prompt &&
    a.days_of_week === b.days_of_week &&
    a.time_of_day === b.time_of_day &&
    a.timezone === b.timezone &&
    a.is_recurring === b.is_recurring &&
    a.recurrence === b.recurrence &&
    a.recurrence_interval === b.recurrence_interval &&
    a.month_week === b.month_week &&
    a.month_day === b.month_day &&
    a.month === b.month &&
    a.enabled === b.enabled &&
    a.delivery_mode === b.delivery_mode &&
    a.delivery_user_id === b.delivery_user_id &&
    JSON.stringify(a.skill_ids ?? []) === JSON.stringify(b.skill_ids ?? [])
);

export const formatStatusLabel = (status: string, formatMessage: FormatMessage): string => {
    switch (status) {
    case 'success':
        return formatMessage({defaultMessage: 'Succeeded'});
    case 'failed':
        return formatMessage({defaultMessage: 'Failed'});
    case 'skipped':
        return formatMessage({defaultMessage: 'Skipped'});
    case 'running':
        return formatMessage({defaultMessage: 'Running'});
    default:
        return status || formatMessage({defaultMessage: 'Unknown'});
    }
};

export const SKIP_REASON_CANCELED = 'canceled';

/** A manager canceled the run: stored as failed with reason `canceled`. */
export const isCanceledRun = (status: string, reason?: string): boolean =>
    status === 'failed' && reason === SKIP_REASON_CANCELED;

export const formatSkipReason = (reason: string, formatMessage: FormatMessage): string => {
    switch (reason) {
    case 'daily_limit_reached':
        return formatMessage({defaultMessage: 'Daily fire limit reached'});
    case 'min_interval':
        return formatMessage({defaultMessage: 'Minimum interval not met'});
    case 'cluster_capacity':
        return formatMessage({defaultMessage: 'Cluster at capacity'});
    case 'disabled':
        return formatMessage({defaultMessage: 'Routine was disabled'});
    case 'system_disabled':
        return formatMessage({defaultMessage: 'Routines are turned off'});
    case 'license':
        return formatMessage({defaultMessage: 'License does not allow Routines'});
    case 'agent_unavailable':
        return formatMessage({defaultMessage: 'Agent unavailable'});
    case 'access_denied':
        return formatMessage({defaultMessage: 'Access denied'});
    case 'channel_delivery_deferred':
        return formatMessage({defaultMessage: 'Channel delivery not available yet'});
    case 'tools_need_approval':
        return formatMessage({defaultMessage: 'Tools required approval'});
    case 'skills_missing':
        return formatMessage({defaultMessage: 'Pinned skills missing'});
    case 'incomplete_goal':
        return formatMessage({defaultMessage: 'Goal not completed'});
    case 'result_not_reported':
        return formatMessage({defaultMessage: 'Result not reported'});
    case SKIP_REASON_CANCELED:
        return formatMessage({defaultMessage: 'Canceled'});
    case 'interrupted':
        return formatMessage({defaultMessage: 'Interrupted by a server restart'});
    default:
        return reason;
    }
};

export const collectFieldErrors = (
    fields: FormFields,
    formatMessage: FormatMessage,
    useMilitaryTime = true,
): FieldErrors => {
    const errs: FieldErrors = {};
    if (!fields.title.trim()) {
        errs.title = formatMessage({defaultMessage: 'Title is required'});
    }
    if (!fields.prompt.trim()) {
        errs.prompt = formatMessage({defaultMessage: 'Instructions are required'});
    }
    if (!fields.time_of_day.trim()) {
        errs.time_of_day = formatMessage({defaultMessage: 'Time is required'});
    } else if (!isValidTimeOfDay(fields.time_of_day)) {
        errs.time_of_day = useMilitaryTime ?
            formatMessage({defaultMessage: 'Use 24-hour time as HH:MM (for example 09:00 or 17:30)'}) :
            formatMessage({defaultMessage: 'Use time as H:MM AM/PM (for example 9:00 AM or 5:30 PM)'});
    }
    if (!fields.timezone.trim()) {
        errs.timezone = formatMessage({defaultMessage: 'Timezone is required'});
    } else if (!isValidTimezone(fields.timezone)) {
        errs.timezone = formatMessage({defaultMessage: 'Select a valid timezone'});
    }
    const recurrence = fields.recurrence || RECURRENCE_WEEKLY;
    if (
        recurrence === RECURRENCE_ONCE ||
        recurrence === RECURRENCE_WEEKLY ||
        recurrence === RECURRENCE_CUSTOM ||
        recurrence === RECURRENCE_DAILY ||
        recurrence === RECURRENCE_WEEKDAYS
    ) {
        if (!fields.days_of_week) {
            errs.days_of_week = formatMessage({defaultMessage: 'Select at least one day'});
        }
    }
    return errs;
};
