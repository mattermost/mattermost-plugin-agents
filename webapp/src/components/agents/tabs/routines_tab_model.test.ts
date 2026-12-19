// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {
    collectFieldErrors,
    emptyForm,
    isValidTimeOfDay,
    isValidTimezone,
    normalizeTimeOfDay,
    toInput,
} from './routines_tab_model';

const fmt = ({defaultMessage}: {defaultMessage: string}) => defaultMessage;

describe('normalizeTimeOfDay', () => {
    test.each([
        ['09:00', '09:00'],
        ['9:00', '09:00'],
        ['1:30', '01:30'],
        ['17:30', '17:30'],
        ['00:00', '00:00'],
        ['23:59', '23:59'],
    ])('normalizes %j to %j', (raw, want) => {
        expect(normalizeTimeOfDay(raw)).toBe(want);
    });

    test.each([
        '9:00 AM',
        '01:30 PM',
        '24:00',
        '12:60',
        'abc',
        '',
    ])('rejects %j', (raw) => {
        expect(normalizeTimeOfDay(raw)).toBeNull();
        expect(isValidTimeOfDay(raw)).toBe(false);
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
    test('flags 12-hour time that the server would reject', () => {
        const fields = {...emptyForm('user1', 'America/Toronto'), title: 't', prompt: 'p', time_of_day: '9:00 AM'};
        expect(collectFieldErrors(fields, fmt).time_of_day).toMatch(/HH:MM/);
    });

    test('accepts padded and unpadded 24-hour times', () => {
        const base = {...emptyForm('user1', 'UTC'), title: 't', prompt: 'p'};
        expect(collectFieldErrors({...base, time_of_day: '09:00'}, fmt).time_of_day).toBeUndefined();
        expect(collectFieldErrors({...base, time_of_day: '9:00'}, fmt).time_of_day).toBeUndefined();
    });

    test('flags invalid timezone', () => {
        const fields = {...emptyForm('user1', 'Nope'), title: 't', prompt: 'p'};
        expect(collectFieldErrors(fields, fmt).timezone).toMatch(/IANA/);
    });
});

describe('toInput', () => {
    test('pads H:MM before send so create/update match server Validate', () => {
        const fields = {...emptyForm('user1', 'UTC'), title: 't', prompt: 'p', time_of_day: '9:05', enabled: false};
        expect(toInput(fields).time_of_day).toBe('09:05');
        expect(toInput(fields).enabled).toBe(false);
    });
});
