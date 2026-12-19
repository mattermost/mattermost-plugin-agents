// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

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

export const emptyForm = (deliveryUserId: string, timezone: string): FormFields => ({
    title: '',
    prompt: '',
    days_of_week: DAYS_WEEKDAYS,
    time_of_day: '09:00',
    timezone: timezone || 'UTC',
    is_recurring: true,
    enabled: false, // Enable from the list Switch after save — not on create/edit form.
    delivery_mode: 'dm',
    delivery_user_id: deliveryUserId,
    skill_ids: [],
});

export const routineToFields = (r: Routine, fallbackUserId: string): FormFields => ({
    title: r.title,
    prompt: r.prompt,
    days_of_week: r.days_of_week,
    time_of_day: r.time_of_day,
    timezone: r.timezone,
    is_recurring: r.is_recurring,
    enabled: r.enabled,
    delivery_mode: r.delivery_mode || 'dm',
    delivery_user_id: r.delivery_user_id || fallbackUserId,
    skill_ids: r.skill_ids ?? [],
});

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

/** e.g. "Weekdays at 2:56 PM America/Toronto" for the Routine list title row. */
export const formatScheduleSummary = (
    daysOfWeek: number,
    timeOfDay: string,
    timezone: string,
    useMilitaryTime: boolean,
    formatMessage: FormatMessage,
    dayLabels: Record<(typeof WEEKDAYS)[number]['labelId'], string>,
): string => {
    const days = formatDaysOfWeekLabel(daysOfWeek, formatMessage, dayLabels);
    const time = formatTimeOfDay(timeOfDay, useMilitaryTime);
    return formatMessage(
        {defaultMessage: '{days} at {time} {timezone}'},
        {days, time, timezone: timezone.trim()},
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

export const toInput = (fields: FormFields, updatedAt?: number): RoutineInput => {
    const normalizedTime = normalizeTimeOfDay(fields.time_of_day) ?? fields.time_of_day.trim();
    return {
        title: fields.title.trim(),
        prompt: fields.prompt.trim(),
        days_of_week: fields.days_of_week,
        time_of_day: normalizedTime,
        timezone: fields.timezone.trim(),
        is_recurring: fields.is_recurring,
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
    a.enabled === b.enabled &&
    a.delivery_mode === b.delivery_mode &&
    a.delivery_user_id === b.delivery_user_id &&
    JSON.stringify(a.skill_ids ?? []) === JSON.stringify(b.skill_ids ?? [])
);

type FormatMessage = (descriptor: {defaultMessage: string}) => string;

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
        errs.timezone = formatMessage({defaultMessage: 'Enter a valid IANA timezone (for example America/Toronto)'});
    }
    if (!fields.days_of_week) {
        errs.days_of_week = formatMessage({defaultMessage: 'Select at least one day'});
    }
    return errs;
};
