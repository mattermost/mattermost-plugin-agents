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

let draftKeyCounter = 0;
export const nextDraftKey = () => {
    draftKeyCounter += 1;
    return `draft-${Date.now()}-${draftKeyCounter}`;
};

export const emptyForm = (deliveryUserId: string, timezone: string): FormFields => ({
    title: '',
    prompt: '',
    days_of_week: 62,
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

export const toInput = (fields: FormFields, updatedAt?: number): RoutineInput => ({
    title: fields.title.trim(),
    prompt: fields.prompt.trim(),
    days_of_week: fields.days_of_week,
    time_of_day: fields.time_of_day.trim(),
    timezone: fields.timezone.trim(),
    is_recurring: fields.is_recurring,
    enabled: fields.enabled,
    delivery_mode: fields.delivery_mode || 'dm',
    delivery_user_id: fields.delivery_user_id,
    skill_ids: fields.skill_ids ?? [],
    ...(typeof updatedAt === 'number' ? {updated_at: updatedAt} : {}),
});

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

export const collectFieldErrors = (fields: FormFields, formatMessage: FormatMessage): FieldErrors => {
    const errs: FieldErrors = {};
    if (!fields.title.trim()) {
        errs.title = formatMessage({defaultMessage: 'Title is required'});
    }
    if (!fields.prompt.trim()) {
        errs.prompt = formatMessage({defaultMessage: 'Instructions are required'});
    }
    if (!fields.time_of_day.trim()) {
        errs.time_of_day = formatMessage({defaultMessage: 'Time is required'});
    }
    if (!fields.timezone.trim()) {
        errs.timezone = formatMessage({defaultMessage: 'Timezone is required'});
    }
    if (!fields.days_of_week) {
        errs.days_of_week = formatMessage({defaultMessage: 'Select at least one day'});
    }
    return errs;
};
