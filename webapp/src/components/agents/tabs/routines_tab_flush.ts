// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {Routine, RoutineInput} from '@/types';

import {
    fieldsEqual,
    routineToFields,
    serializeItems,
    toInput,
    type FormFields,
    type WorkingItem,
} from './routines_tab_model';

export type BaselineRaw = {
    key: string;
    serverId: string | null;
    deleted: boolean;
    fields: FormFields;
};

export type FlushAPI = {
    create: (agentId: string, input: RoutineInput) => Promise<Routine>;
    update: (agentId: string, id: string, input: RoutineInput) => Promise<Routine>;
    remove: (agentId: string, id: string) => Promise<void>;
    setEnabled: (agentId: string, id: string, enabled: boolean) => Promise<Routine>;
};

export type FlushOptions = {
    agentId: string;
    working: WorkingItem[];
    baseline: BaselineRaw[];
    currentUserId: string;
    api: FlushAPI;
    onProgress?: (state: {working: WorkingItem[]; baselineSerialized: string}) => void;
};

const cloneFields = (fields: FormFields): FormFields => ({...fields, skill_ids: [...(fields.skill_ids ?? [])]});

const toBaselineRaw = (item: WorkingItem): BaselineRaw => ({
    key: item.key,
    serverId: item.serverId ?? null,
    deleted: item.deleted,
    fields: cloneFields(item.fields),
});

/** Serialize a mutable baseline map the same way as tab state. */
export const serializeBaselineMap = (baselineByKey: Map<string, BaselineRaw>): string => (
    serializeItems([...baselineByKey.values()].map((raw) => ({
        key: raw.key,
        ...(raw.serverId === null ? {} : {serverId: raw.serverId}),
        deleted: raw.deleted,
        fields: raw.fields,
    })))
);

/**
 * Persist local Routine drafts sequentially. After each successful write, updates
 * `working` and `baselineByKey` so a later retry does not replay completed work.
 * Update responses ignore Enabled on the server — pending enable is preserved and
 * applied via setEnabled.
 */
export async function flushWorkingItems(opts: FlushOptions): Promise<{
    working: WorkingItem[];
    baselineSerialized: string;
}> {
    const {agentId, currentUserId, api, onProgress} = opts;
    let working = opts.working.map((item) => ({...item, fields: cloneFields(item.fields)}));
    const baselineByKey = new Map(opts.baseline.map((raw) => [raw.key, {
        ...raw,
        fields: cloneFields(raw.fields),
    }]));

    const publish = () => {
        onProgress?.({
            working,
            baselineSerialized: serializeBaselineMap(baselineByKey),
        });
    };

    // Sequential: each Routine row must finish before the next (HA-safe order + stop on first failure).
    for (const item of working) {
        if (item.deleted) {
            if (item.serverId) {
                // eslint-disable-next-line no-await-in-loop -- persist one Routine at a time
                await api.remove(agentId, item.serverId);
            }
            working = working.filter((row) => row.key !== item.key);
            baselineByKey.delete(item.key);
            publish();
            continue;
        }
        if (!item.serverId) {
            // eslint-disable-next-line no-await-in-loop -- persist one Routine at a time
            const created = await api.create(agentId, toInput(item.fields));
            const nextFields = routineToFields(created, currentUserId);
            working = working.map((row) => (
                row.key === item.key ? {
                    ...row,
                    key: created.id,
                    serverId: created.id,
                    updatedAt: created.update_at,
                    nextRunAt: created.next_run_at,
                    fields: nextFields,
                } : row
            ));
            baselineByKey.delete(item.key);
            baselineByKey.set(created.id, {
                key: created.id,
                serverId: created.id,
                deleted: false,
                fields: cloneFields(nextFields),
            });
            publish();
            continue;
        }

        const prior = baselineByKey.get(item.key);
        const priorFields = prior?.fields;
        const pendingEnabled = Boolean(item.fields.enabled);
        const scheduleChanged = !priorFields || !fieldsEqual(
            {...priorFields, enabled: pendingEnabled},
            item.fields,
        );
        if (scheduleChanged) {
            // eslint-disable-next-line no-await-in-loop -- persist one Routine at a time
            const updated = await api.update(agentId, item.serverId, toInput(item.fields, item.updatedAt));

            // Update does not change Enabled; keep the pending toggle for setEnabled / retries.
            const nextFields = {
                ...routineToFields(updated, currentUserId),
                enabled: pendingEnabled,
            };
            working = working.map((row) => (
                row.key === item.key ? {
                    ...row,
                    updatedAt: updated.update_at,
                    nextRunAt: updated.next_run_at,
                    fields: nextFields,
                } : row
            ));

            // Baseline schedule matches server; enabled stays at prior until setEnabled succeeds.
            baselineByKey.set(item.key, {
                key: item.key,
                serverId: item.serverId,
                deleted: false,
                fields: {
                    ...cloneFields(nextFields),
                    enabled: priorFields ? priorFields.enabled : nextFields.enabled,
                },
            });
            publish();
        }

        const afterSchedule = working.find((row) => row.key === item.key) ?? item;
        const baselineAfter = baselineByKey.get(item.key)?.fields;
        if (!baselineAfter || baselineAfter.enabled !== afterSchedule.fields.enabled) {
            // eslint-disable-next-line no-await-in-loop -- persist one Routine at a time
            const enabledRow = await api.setEnabled(
                agentId,
                afterSchedule.serverId!,
                Boolean(afterSchedule.fields.enabled),
            );

            // Adopt the whole response so version and schedule match server state (avoids
            // taking a new update_at while keeping a stale local title/schedule).
            const nextItem: WorkingItem = {
                ...afterSchedule,
                updatedAt: enabledRow.update_at,
                nextRunAt: enabledRow.next_run_at,
                fields: {
                    ...routineToFields(enabledRow, currentUserId),
                    enabled: Boolean(afterSchedule.fields.enabled),
                },
            };
            working = working.map((row) => (row.key === item.key ? nextItem : row));
            baselineByKey.set(item.key, toBaselineRaw(nextItem));
            publish();
        }
    }

    return {
        working,
        baselineSerialized: serializeBaselineMap(baselineByKey),
    };
}

/** Drop an empty new draft on Back; keep edits already synced into items. */
export function itemsAfterCloseForm(
    items: WorkingItem[],
    editingKey: string,
    form: FormFields,
): WorkingItem[] {
    const item = items.find((i) => i.key === editingKey);
    if (item && !item.serverId && !form.title.trim() && !form.prompt.trim()) {
        return items.filter((i) => i.key !== editingKey);
    }
    return items;
}

export function parseBaseline(serialized: string): BaselineRaw[] {
    return JSON.parse(serialized) as BaselineRaw[];
}
