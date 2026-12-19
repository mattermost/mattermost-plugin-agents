// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {
    DAYS_EVERY_DAY,
    DAYS_WEEKDAYS,
    DAYS_WEEKEND,
    applyMeridiem,
    collectFieldErrors,
    emptyForm,
    formatScheduleSummary,
    formatTimeOfDay,
    getMeridiem,
    isValidTimeOfDay,
    isValidTimezone,
    normalizeTimeOfDay,
    toInput,
} from './routines_tab_model';

const fmt = ({defaultMessage}: {defaultMessage: string}, values?: Record<string, string>) => {
    if (!values) {
        return defaultMessage;
    }
    return defaultMessage.replace(/\{(\w+)\}/g, (_, key: string) => values[key] ?? '');
};

const dayLabels = {
    mon: 'Mon',
    tue: 'Tue',
    wed: 'Wed',
    thu: 'Thu',
    fri: 'Fri',
    sat: 'Sat',
    sun: 'Sun',
};

describe('normalizeTimeOfDay', () => {
    test.each([
        ['09:00', '09:00'],
        ['9:00', '09:00'],
        ['1:30', '01:30'],
        ['17:30', '17:30'],
        ['00:00', '00:00'],
        ['23:59', '23:59'],
        ['9:00 AM', '09:00'],
        ['9:00 am', '09:00'],
        ['12:00 AM', '00:00'],
        ['12:00 PM', '12:00'],
        ['1:30 PM', '13:30'],
        ['01:30 PM', '13:30'],
    ])('normalizes %j to %j', (raw, want) => {
        expect(normalizeTimeOfDay(raw)).toBe(want);
    });

    test.each([
        '13:00 PM',
        '0:30 AM',
        '24:00',
        '12:60',
        'abc',
        '',
    ])('rejects %j', (raw) => {
        expect(normalizeTimeOfDay(raw)).toBeNull();
        expect(isValidTimeOfDay(raw)).toBe(false);
    });
});

describe('formatTimeOfDay', () => {
    test('formats military as HH:MM', () => {
        expect(formatTimeOfDay('09:00', true)).toBe('09:00');
        expect(formatTimeOfDay('17:30', true)).toBe('17:30');
    });

    test('formats 12-hour with meridiem', () => {
        expect(formatTimeOfDay('09:00', false)).toBe('9:00 AM');
        expect(formatTimeOfDay('00:00', false)).toBe('12:00 AM');
        expect(formatTimeOfDay('12:00', false)).toBe('12:00 PM');
        expect(formatTimeOfDay('17:30', false)).toBe('5:30 PM');
    });
});

describe('formatScheduleSummary', () => {
    test('summarizes weekdays', () => {
        expect(formatScheduleSummary(DAYS_WEEKDAYS, '14:56', 'America/Toronto', false, fmt, dayLabels)).
            toBe('Weekdays at 2:56 PM America/Toronto');
    });

    test('summarizes every day and weekends', () => {
        expect(formatScheduleSummary(DAYS_EVERY_DAY, '09:00', 'UTC', true, fmt, dayLabels)).
            toBe('Every day at 09:00 UTC');
        expect(formatScheduleSummary(DAYS_WEEKEND, '10:00', 'UTC', false, fmt, dayLabels)).
            toBe('Weekends at 10:00 AM UTC');
    });

    test('lists custom days', () => {
        // Mon | Wed | Fri
        expect(formatScheduleSummary(2 | 8 | 32, '17:30', 'UTC', false, fmt, dayLabels)).
            toBe('Mon, Wed, Fri at 5:30 PM UTC');
    });
});

describe('getMeridiem / applyMeridiem', () => {
    test('reads AM/PM from HH:MM', () => {
        expect(getMeridiem('09:00')).toBe('am');
        expect(getMeridiem('00:00')).toBe('am');
        expect(getMeridiem('12:00')).toBe('pm');
        expect(getMeridiem('17:30')).toBe('pm');
    });

    test('flips period without changing minutes', () => {
        expect(applyMeridiem('09:00', 'pm')).toBe('21:00');
        expect(applyMeridiem('21:00', 'am')).toBe('09:00');
        expect(applyMeridiem('00:00', 'pm')).toBe('12:00');
        expect(applyMeridiem('12:00', 'am')).toBe('00:00');
        expect(applyMeridiem('17:30', 'am')).toBe('05:30');
        expect(applyMeridiem('05:30', 'pm')).toBe('17:30');
    });
});

describe('isValidTimezone', () => {
    test('accepts America/Toronto and UTC', () => {
        expect(isValidTimezone('America/Toronto')).toBe(true);
        expect(isValidTimezone('UTC')).toBe(true);
    });

    test('rejects empty and unknown zones', () => {
        expect(isValidTimezone('')).toBe(false);
        expect(isValidTimezone('Not/AZone')).toBe(false);
    });
});

describe('collectFieldErrors', () => {
    test('accepts 12-hour input and military HH:MM', () => {
        const base = {...emptyForm('user1', 'UTC'), title: 't', prompt: 'p'};
        expect(collectFieldErrors({...base, time_of_day: '9:00 AM'}, fmt, false).time_of_day).toBeUndefined();
        expect(collectFieldErrors({...base, time_of_day: '09:00'}, fmt, true).time_of_day).toBeUndefined();
        expect(collectFieldErrors({...base, time_of_day: '9:00'}, fmt, true).time_of_day).toBeUndefined();
    });

    test('flags invalid time with preference-aware copy', () => {
        const fields = {...emptyForm('user1', 'UTC'), title: 't', prompt: 'p', time_of_day: 'abc'};
        expect(collectFieldErrors(fields, fmt, true).time_of_day).toMatch(/HH:MM/);
        expect(collectFieldErrors(fields, fmt, false).time_of_day).toMatch(/AM\/PM/);
    });

    test('flags invalid timezone', () => {
        const fields = {...emptyForm('user1', 'Nope'), title: 't', prompt: 'p'};
        expect(collectFieldErrors(fields, fmt).timezone).toMatch(/IANA/);
    });
});

describe('toInput', () => {
    test('pads H:MM and converts 12-hour before send so create/update match server Validate', () => {
        const base = {...emptyForm('user1', 'UTC'), title: 't', prompt: 'p', enabled: false};
        expect(toInput({...base, time_of_day: '9:05'}).time_of_day).toBe('09:05');
        expect(toInput({...base, time_of_day: '5:30 PM'}).time_of_day).toBe('17:30');
        expect(toInput({...base, time_of_day: '9:05'}).enabled).toBe(false);
    });
});
