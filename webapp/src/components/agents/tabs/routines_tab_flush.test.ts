// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {Routine, RoutineInput} from '@/types';

import {
    flushWorkingItems,
    itemsAfterCloseForm,
    parseBaseline,
    type FlushAPI,
} from './routines_tab_flush';
import {emptyForm, serializeItems, type FormFields, type WorkingItem} from './routines_tab_model';

const USER = 'user_me';
const AGENT = 'agent1';

function makeRoutine(overrides: Partial<Routine> & Pick<Routine, 'id' | 'title'>): Routine {
    return {
        prompt: 'Do work',
        agent_id: AGENT,
        owner_user_id: USER,
        days_of_week: 62,
        time_of_day: '09:00',
        timezone: 'UTC',
        is_recurring: true,
        enabled: true,
        delivery_mode: 'dm',
        delivery_user_id: USER,
        skill_ids: [],
        next_run_at: 1000,
        last_run_at: 0,
        run_count: 0,
        last_status: '',
        create_at: 1,
        update_at: 10,
        delete_at: 0,
        ...overrides,
    };
}

function savedItem(id: string, fields: Partial<FormFields> = {}): WorkingItem {
    const base = emptyForm(USER, 'UTC');
    return {
        key: id,
        serverId: id,
        updatedAt: 10,
        nextRunAt: 1000,
        deleted: false,

        // Saved rows default enabled (server state); emptyForm drafts start disabled.
        fields: {...base, title: 'Saved', prompt: 'Prompt', enabled: true, ...fields},
    };
}

function draftItem(key: string, fields: Partial<FormFields> = {}): WorkingItem {
    const base = emptyForm(USER, 'UTC');
    return {
        key,
        deleted: false,
        fields: {...base, ...fields},
    };
}

function mockAPI(partial: Partial<FlushAPI> = {}): FlushAPI & {
    calls: {create: RoutineInput[]; update: Array<{id: string; input: RoutineInput}>; remove: string[]; setEnabled: Array<{id: string; enabled: boolean}>};
} {
    const calls = {
        create: [] as RoutineInput[],
        update: [] as Array<{id: string; input: RoutineInput}>,
        remove: [] as string[],
        setEnabled: [] as Array<{id: string; enabled: boolean}>,
    };
    return {
        calls,
        create: partial.create ?? (async (_agentId, input) => {
            calls.create.push(input);
            return makeRoutine({id: 'created1', title: input.title, prompt: input.prompt, enabled: Boolean(input.enabled), update_at: 20});
        }),
        update: partial.update ?? (async (_agentId, id, input) => {
            calls.update.push({id, input});

            // Server Update ignores Enabled (matches routines.Service.Update).
            return makeRoutine({
                id,
                title: input.title,
                prompt: input.prompt,
                days_of_week: input.days_of_week,
                time_of_day: input.time_of_day,
                timezone: input.timezone,
                is_recurring: input.is_recurring,
                enabled: true,
                update_at: (input.updated_at ?? 10) + 1,
            });
        }),
        remove: partial.remove ?? (async (_agentId, id) => {
            calls.remove.push(id);
        }),
        setEnabled: partial.setEnabled ?? (async (_agentId, id, enabled) => {
            calls.setEnabled.push({id, enabled});
            const lastUpdate = [...calls.update].reverse().find((row) => row.id === id)?.input;
            return makeRoutine({
                id,
                title: lastUpdate?.title ?? 'Saved',
                prompt: lastUpdate?.prompt ?? 'Do work',
                ...(lastUpdate ? {
                    days_of_week: lastUpdate.days_of_week,
                    time_of_day: lastUpdate.time_of_day,
                    timezone: lastUpdate.timezone,
                    is_recurring: lastUpdate.is_recurring,
                } : {}),
                enabled,
                update_at: 30,
            });
        }),
    };
}

describe('flushWorkingItems', () => {
    test('edit + disable in one save calls update then setEnabled with the pending toggle', async () => {
        const item = savedItem('r1', {title: 'Morning', enabled: true});
        const edited: WorkingItem = {
            ...item,
            fields: {...item.fields, title: 'Evening', enabled: false},
        };
        const api = mockAPI();

        const result = await flushWorkingItems({
            agentId: AGENT,
            working: [edited],
            baseline: parseBaseline(serializeItems([item])),
            currentUserId: USER,
            api,
        });

        expect(api.calls.update).toHaveLength(1);
        expect(api.calls.update[0].input.title).toBe('Evening');
        expect(api.calls.setEnabled).toEqual([{id: 'r1', enabled: false}]);
        expect(result.working[0].fields.enabled).toBe(false);
        expect(result.working[0].fields.title).toBe('Evening');
    });

    test('retry after a later failure does not replay a successful create', async () => {
        const draft = draftItem('draft-1', {title: 'New', prompt: 'Go'});
        const other = savedItem('r2', {title: 'Other'});
        const failingOther: WorkingItem = {
            ...other,
            fields: {...other.fields, title: 'Other edited'},
        };

        let failNextR2Update = true;
        const api = mockAPI();
        api.update = async (_agentId, id, input) => {
            api.calls.update.push({id, input});
            if (id === 'r2' && failNextR2Update) {
                failNextR2Update = false;
                throw new Error('network');
            }
            return makeRoutine({id, title: input.title, prompt: input.prompt, update_at: 40});
        };

        const baseline = parseBaseline(serializeItems([other]));
        let progressBaseline = serializeItems([other]);
        let progressWorking: WorkingItem[] = [draft, failingOther];

        await expect(flushWorkingItems({
            agentId: AGENT,
            working: progressWorking,
            baseline,
            currentUserId: USER,
            api,
            onProgress: ({working, baselineSerialized}) => {
                progressWorking = working;
                progressBaseline = baselineSerialized;
            },
        })).rejects.toThrow('network');

        expect(api.calls.create).toHaveLength(1);
        expect(api.calls.create[0].enabled).toBe(false);
        expect(api.calls.setEnabled).toHaveLength(0);
        expect(progressWorking.some((row) => row.serverId === 'created1')).toBe(true);

        // Second save (retry) with reconciled state — create must not run again.
        api.calls.create.length = 0;
        const retry = await flushWorkingItems({
            agentId: AGENT,
            working: progressWorking,
            baseline: parseBaseline(progressBaseline),
            currentUserId: USER,
            api,
        });

        expect(api.calls.create).toHaveLength(0);
        expect(api.calls.update.some((c) => c.id === 'created1')).toBe(false);
        expect(retry.working.find((row) => row.serverId === 'created1')?.fields.title).toBe('New');
        expect(retry.working.find((row) => row.serverId === 'r2')?.fields.title).toBe('Other edited');
    });

    test('retry after update succeeds but setEnabled fails only retries setEnabled', async () => {
        const item = savedItem('r1', {title: 'Morning', enabled: true});
        const edited: WorkingItem = {
            ...item,
            fields: {...item.fields, title: 'Evening', enabled: false},
        };

        let enableFails = true;
        const api = mockAPI();
        api.setEnabled = async (_agentId, id, enabled) => {
            if (enableFails) {
                enableFails = false;
                throw new Error('enable failed');
            }
            api.calls.setEnabled.push({id, enabled});
            return makeRoutine({id, title: 'Evening', enabled, update_at: 50});
        };

        let progressBaseline = serializeItems([item]);
        let progressWorking = [edited];

        await expect(flushWorkingItems({
            agentId: AGENT,
            working: progressWorking,
            baseline: parseBaseline(progressBaseline),
            currentUserId: USER,
            api,
            onProgress: ({working, baselineSerialized}) => {
                progressWorking = working;
                progressBaseline = baselineSerialized;
            },
        })).rejects.toThrow('enable failed');

        expect(api.calls.update).toHaveLength(1);
        expect(progressWorking[0].fields.enabled).toBe(false);

        api.calls.update.length = 0;
        const retry = await flushWorkingItems({
            agentId: AGENT,
            working: progressWorking,
            baseline: parseBaseline(progressBaseline),
            currentUserId: USER,
            api,
        });

        expect(api.calls.update).toHaveLength(0);
        expect(api.calls.setEnabled).toEqual([{id: 'r1', enabled: false}]);
        expect(retry.working[0].fields.enabled).toBe(false);
    });

    test('setEnabled response updates updatedAt so a later failure does not leave a stale version', async () => {
        const first = savedItem('r1', {title: 'First', enabled: true});
        const second = savedItem('r2', {title: 'Second', enabled: true});
        const working: WorkingItem[] = [
            {...first, fields: {...first.fields, enabled: false}},
            {...second, fields: {...second.fields, title: 'Second edited'}},
        ];

        let failR2 = true;
        const api = mockAPI({
            update: async (_agentId, id, input) => {
                api.calls.update.push({id, input});
                if (id === 'r2' && failR2) {
                    failR2 = false;
                    throw new Error('r2 failed');
                }
                return makeRoutine({id, title: input.title, prompt: input.prompt, update_at: 99});
            },
        });
        api.setEnabled = async (_agentId, id, enabled) => {
            api.calls.setEnabled.push({id, enabled});
            return makeRoutine({
                id,
                title: 'First',
                enabled,
                update_at: 77,
                next_run_at: 0,
            });
        };

        let progressWorking = working;
        await expect(flushWorkingItems({
            agentId: AGENT,
            working,
            baseline: parseBaseline(serializeItems([first, second])),
            currentUserId: USER,
            api,
            onProgress: ({working: next}) => {
                progressWorking = next;
            },
        })).rejects.toThrow('r2 failed');

        expect(api.calls.setEnabled).toEqual([{id: 'r1', enabled: false}]);
        expect(progressWorking.find((row) => row.key === 'r1')?.updatedAt).toBe(77);
        expect(progressWorking.find((row) => row.key === 'r1')?.nextRunAt).toBe(0);
        expect(progressWorking.find((row) => row.key === 'r1')?.fields.enabled).toBe(false);
    });

    test('setEnabled adopts the server schedule so a concurrent edit is not overwritten later', async () => {
        const item = savedItem('r1', {title: 'Morning', enabled: true});
        const working: WorkingItem[] = [
            {...item, fields: {...item.fields, enabled: false}},
        ];

        const api = mockAPI();
        api.setEnabled = async (_agentId, id, enabled) => {
            api.calls.setEnabled.push({id, enabled});

            // Another manager saved "Noon" before this enable toggle.
            return makeRoutine({id, title: 'Noon', prompt: 'Do work', enabled, update_at: 21});
        };

        const result = await flushWorkingItems({
            agentId: AGENT,
            working,
            baseline: parseBaseline(serializeItems([item])),
            currentUserId: USER,
            api,
        });

        expect(result.working[0].fields.title).toBe('Noon');
        expect(result.working[0].updatedAt).toBe(21);
        expect(result.working[0].fields.enabled).toBe(false);

        // A later local title edit must send the concurrent version, not the stale load.
        const edited: WorkingItem = {
            ...result.working[0],
            fields: {...result.working[0].fields, title: 'Evening'},
        };
        await flushWorkingItems({
            agentId: AGENT,
            working: [edited],
            baseline: parseBaseline(result.baselineSerialized),
            currentUserId: USER,
            api,
        });
        expect(api.calls.update[0].input).toEqual(expect.objectContaining({
            title: 'Evening',
            updated_at: 21,
        }));
    });
});

describe('itemsAfterCloseForm', () => {
    test('keeps edits synced into items when leaving an existing Routine', () => {
        const item = savedItem('r1', {title: 'Morning'});
        const form = {...item.fields, title: 'Evening'};
        const next = itemsAfterCloseForm(
            [{...item, fields: form}],
            item.key,
            form,
        );
        expect(next).toHaveLength(1);
        expect(next[0].fields.title).toBe('Evening');
    });

    test('keeps a new draft that already has title or prompt', () => {
        const draft = draftItem('draft-1', {title: 'Started', prompt: ''});
        const next = itemsAfterCloseForm([draft], draft.key, draft.fields);
        expect(next).toEqual([draft]);
    });

    test('drops an empty new draft', () => {
        const draft = draftItem('draft-1');
        const next = itemsAfterCloseForm([draft], draft.key, draft.fields);
        expect(next).toEqual([]);
    });
});
