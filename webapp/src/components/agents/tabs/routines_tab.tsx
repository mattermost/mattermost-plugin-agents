// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {forwardRef, useCallback, useEffect, useImperativeHandle, useMemo, useRef, useState} from 'react';
import {FormattedMessage, useIntl} from 'react-intl';
import {useSelector} from 'react-redux';
import {ArrowLeftIcon} from '@mattermost/compass-icons/components';

import {Button} from '@mattermost/compass-ui/components/button';
import {Checkbox} from '@mattermost/compass-ui/components/checkbox';
import {EmptyState} from '@mattermost/compass-ui/components/empty-state';
import {FieldMessage} from '@mattermost/compass-ui/components/field-message';
import {Icon} from '@mattermost/compass-ui/components/icon';
import {IconButton} from '@mattermost/compass-ui/components/icon-button';
import {SectionNotice} from '@mattermost/compass-ui/components/section-notice';
import {Spinner} from '@mattermost/compass-ui/components/spinner';
import {TextArea} from '@mattermost/compass-ui/components/text-area';
import {TextInput} from '@mattermost/compass-ui/components/text-input';
import {GlobalState} from '@mattermost/types/store';

import {
    createAgentRoutine,
    deleteAgentRoutine,
    listAgentRoutines,
    setAgentRoutineEnabled,
    updateAgentRoutine,
} from '@/client';
import ConfirmationDialog from '@/components/confirmation_dialog';
import {TooltipAboveModals} from '@/components/dropdown';
import {ToggleSwitch} from '@/components/toggle_switch';
import {Routine} from '@/types';

import {
    Centered,
    DayChip,
    DaysRow,
    EmptyFill,
    FieldLabel,
    FormHeader,
    FormStack,
    FormTitle,
    Header,
    List,
    Row,
    RowActions,
    RowMain,
    RowMeta,
    RowTitle,
    Stack,
    Subtitle,
} from './routines_tab_styles';
import {
    WEEKDAYS,
    collectFieldErrors,
    emptyForm,
    fieldsEqual,
    nextDraftKey,
    routineToFields,
    serializeItems,
    toInput,
    type FieldErrors,
    type FormFields,
    type WorkingItem,
} from './routines_tab_model';

export type RoutinesTabHandle = {

    // Persist local draft creates/updates/deletes for the given agent ID.
    flush: (agentId: string) => Promise<void>;

    // Validate open form / pending drafts. Sets field messages; returns false when invalid.
    validate: () => boolean;
};

type Props = {
    agentId: string | undefined;
    onDirtyChange: (dirty: boolean) => void;
};

const RoutinesTab = forwardRef<RoutinesTabHandle, Props>(({agentId, onDirtyChange}, ref) => {
    const intl = useIntl();
    const currentUserId = useSelector((state: GlobalState) => state.entities.users.currentUserId);
    const userTimezone = useSelector((state: GlobalState) => {
        const user = state.entities.users.profiles[state.entities.users.currentUserId];
        return user?.timezone?.useAutomaticTimezone === 'true' ?
            (user.timezone?.automaticTimezone || 'UTC') :
            (user?.timezone?.manualTimezone || 'UTC');
    });

    const [items, setItems] = useState<WorkingItem[]>([]);
    const [baseline, setBaseline] = useState(() => serializeItems([]));
    const [loading, setLoading] = useState(Boolean(agentId));
    const [loadFailed, setLoadFailed] = useState(false);
    const [actionFailed, setActionFailed] = useState(false);
    const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
    const [editingKey, setEditingKey] = useState<string | null>(null);
    const [form, setForm] = useState<FormFields>(() => emptyForm(currentUserId, userTimezone));
    const [pendingDeleteKey, setPendingDeleteKey] = useState<string | null>(null);
    const mountedRef = useRef(true);
    const itemsRef = useRef(items);
    itemsRef.current = items;
    const formRef = useRef(form);
    formRef.current = form;
    const editingKeyRef = useRef(editingKey);
    editingKeyRef.current = editingKey;

    const visibleItems = useMemo(() => items.filter((item) => !item.deleted), [items]);
    const dirty = serializeItems(items) !== baseline;

    useEffect(() => {
        onDirtyChange(dirty);
    }, [dirty, onDirtyChange]);

    const applyServerList = useCallback((list: Routine[]) => {
        const next: WorkingItem[] = (list ?? []).map((r) => ({
            key: r.id,
            serverId: r.id,
            updatedAt: r.update_at,
            nextRunAt: r.next_run_at,
            deleted: false,
            fields: routineToFields(r, currentUserId),
        }));
        setItems(next);
        setBaseline(serializeItems(next));
        setEditingKey(null);
        setFieldErrors({});
    }, [currentUserId]);

    const reload = useCallback(async () => {
        if (!agentId) {
            setLoading(false);
            setLoadFailed(false);
            return;
        }
        setLoading(true);
        setLoadFailed(false);
        setActionFailed(false);
        try {
            const list = await listAgentRoutines(agentId);
            if (!mountedRef.current) {
                return;
            }
            applyServerList(list);
        } catch {
            if (mountedRef.current) {
                setLoadFailed(true);
            }
        } finally {
            if (mountedRef.current) {
                setLoading(false);
            }
        }
    }, [agentId, applyServerList]);

    useEffect(() => {
        mountedRef.current = true;
        if (!agentId) {
            // Create-agent: keep local drafts; never call list/create without a real ID.
            setLoading(false);
            setLoadFailed(false);
            return () => {
                mountedRef.current = false;
            };
        }
        reload();
        return () => {
            mountedRef.current = false;
        };
    }, [agentId]); // eslint-disable-line react-hooks/exhaustive-deps -- reload when agent identity appears

    useImperativeHandle(ref, () => ({
        validate: () => {
            if (editingKeyRef.current) {
                const errs = collectFieldErrors(formRef.current, intl.formatMessage);
                setFieldErrors(errs);
                return Object.keys(errs).length === 0;
            }
            for (const item of itemsRef.current) {
                if (item.deleted) {
                    continue;
                }
                const errs = collectFieldErrors(item.fields, intl.formatMessage);
                if (Object.keys(errs).length > 0) {
                    setEditingKey(item.key);
                    setForm(item.fields);
                    setFieldErrors(errs);
                    return false;
                }
            }
            setFieldErrors({});
            return true;
        },
        flush: async (flushAgentId: string) => {
            if (!flushAgentId) {
                throw new Error('agent id required to save Routines');
            }

            let working = itemsRef.current.map((item) => ({...item, fields: {...item.fields}}));
            const openKey = editingKeyRef.current;
            if (openKey) {
                const fields = formRef.current;
                const errs = collectFieldErrors(fields, intl.formatMessage);
                if (Object.keys(errs).length > 0) {
                    setFieldErrors(errs);
                    throw new Error('routine validation failed');
                }
                working = working.map((item) => (
                    item.key === openKey ? {
                        ...item,
                        fields: {...fields, title: fields.title.trim(), prompt: fields.prompt.trim()},
                    } : item
                ));
                setEditingKey(null);
                setFieldErrors({});
                setItems(working);
            }

            type BaselineRaw = {
                key: string;
                serverId: string | null;
                deleted: boolean;
                fields: FormFields;
            };
            const baselineByKey = new Map(
                (JSON.parse(baseline) as BaselineRaw[]).map((raw) => [raw.key, raw]),
            );

            try {
                // Sequential: each Routine row must finish before the next (HA-safe order + stop on first failure).
                // After each success, reconcile local state so a retry does not replay completed work.
                for (const item of working) {
                    if (item.deleted) {
                        if (item.serverId) {
                            // eslint-disable-next-line no-await-in-loop -- persist one Routine at a time
                            await deleteAgentRoutine(flushAgentId, item.serverId);
                        }
                        working = working.filter((row) => row.key !== item.key);
                        if (mountedRef.current) {
                            setItems(working);
                        }
                        continue;
                    }
                    if (!item.serverId) {
                        // eslint-disable-next-line no-await-in-loop -- persist one Routine at a time
                        const created = await createAgentRoutine(flushAgentId, toInput(item.fields));
                        working = working.map((row) => (
                            row.key === item.key ? {
                                ...row,
                                key: created.id,
                                serverId: created.id,
                                updatedAt: created.update_at,
                                nextRunAt: created.next_run_at,
                                fields: routineToFields(created, currentUserId),
                            } : row
                        ));
                        if (mountedRef.current) {
                            setItems(working);
                        }
                        continue;
                    }

                    const prior = baselineByKey.get(item.key);
                    const priorFields = prior?.fields;
                    const scheduleChanged = !priorFields || !fieldsEqual(
                        {...priorFields, enabled: item.fields.enabled},
                        item.fields,
                    );
                    if (scheduleChanged) {
                        // eslint-disable-next-line no-await-in-loop -- persist one Routine at a time
                        const updated = await updateAgentRoutine(flushAgentId, item.serverId, toInput(item.fields, item.updatedAt));
                        working = working.map((row) => (
                            row.key === item.key ? {
                                ...row,
                                updatedAt: updated.update_at,
                                nextRunAt: updated.next_run_at,
                                fields: routineToFields(updated, currentUserId),
                            } : row
                        ));
                        if (mountedRef.current) {
                            setItems(working);
                        }
                    }
                    const afterSchedule = working.find((row) => row.key === item.key) ?? item;
                    if (!priorFields || priorFields.enabled !== afterSchedule.fields.enabled) {
                        // eslint-disable-next-line no-await-in-loop -- persist one Routine at a time
                        await setAgentRoutineEnabled(flushAgentId, afterSchedule.serverId!, Boolean(afterSchedule.fields.enabled));
                    }
                }

                const list = await listAgentRoutines(flushAgentId);
                if (mountedRef.current) {
                    applyServerList(list);
                    setActionFailed(false);
                }
            } catch (err) {
                if (mountedRef.current) {
                    setActionFailed(true);
                }
                throw err;
            }
        },
    }), [applyServerList, baseline, currentUserId, intl]);

    const syncFormToItems = (key: string, fields: FormFields) => {
        setItems((prev) => prev.map((item) => (item.key === key ? {...item, fields} : item)));
    };

    const openCreate = () => {
        const key = nextDraftKey();
        const fields = emptyForm(currentUserId, userTimezone);
        setItems((prev) => [...prev, {key, deleted: false, fields}]);
        setEditingKey(key);
        setForm(fields);
        setFieldErrors({});
        setActionFailed(false);
    };

    const openEdit = (item: WorkingItem) => {
        setEditingKey(item.key);
        setForm(item.fields);
        setFieldErrors({});
        setActionFailed(false);
    };

    const updateForm = (fields: FormFields) => {
        setForm(fields);
        if (editingKey) {
            syncFormToItems(editingKey, fields);
        }
        setFieldErrors((prev) => {
            if (Object.keys(prev).length === 0) {
                return prev;
            }
            const next = {...prev};
            if (fields.title.trim()) {
                delete next.title;
            }
            if (fields.prompt.trim()) {
                delete next.prompt;
            }
            if (fields.time_of_day.trim()) {
                delete next.time_of_day;
            }
            if (fields.timezone.trim()) {
                delete next.timezone;
            }
            if (fields.days_of_week) {
                delete next.days_of_week;
            }
            return next;
        });
    };

    const closeForm = () => {
        const key = editingKey;
        if (!key) {
            return;
        }
        const item = items.find((i) => i.key === key);

        // Drop an empty new draft; keep edits already synced into items (no in-tab Cancel).
        if (item && !item.serverId && !form.title.trim() && !form.prompt.trim()) {
            setItems((prev) => prev.filter((i) => i.key !== key));
        }
        setEditingKey(null);
        setFieldErrors({});
        setActionFailed(false);
    };

    const toggleDay = (bit: number) => {
        const next = form.days_of_week & bit ? form.days_of_week & ~bit : form.days_of_week | bit;
        updateForm({...form, days_of_week: next || bit});
    };

    const onToggleEnabled = (item: WorkingItem, enabled: boolean) => {
        setItems((prev) => prev.map((i) => (
            i.key === item.key ? {...i, fields: {...i.fields, enabled}} : i
        )));
    };

    const confirmDelete = () => {
        if (!pendingDeleteKey) {
            return;
        }
        const key = pendingDeleteKey;
        setPendingDeleteKey(null);
        setItems((prev) => {
            const item = prev.find((i) => i.key === key);
            if (!item) {
                return prev;
            }
            if (!item.serverId) {
                return prev.filter((i) => i.key !== key);
            }
            return prev.map((i) => (i.key === key ? {...i, deleted: true} : i));
        });
        if (editingKey === key) {
            setEditingKey(null);
            setFieldErrors({});
        }
    };

    const actionNotice = actionFailed ? (
        <div role='alert'>
            <SectionNotice
                type='danger'
                title={intl.formatMessage({defaultMessage: 'Failed to save Routines. Please try again.'})}
            />
        </div>
    ) : null;

    if (loading) {
        return (
            <Centered>
                <Spinner size='20'/>
            </Centered>
        );
    }

    if (loadFailed) {
        return (
            <SectionNotice
                type='danger'
                title={intl.formatMessage({defaultMessage: 'Failed to load Routines.'})}
            />
        );
    }

    if (editingKey) {
        const dayLabels: Record<string, string> = {
            mon: intl.formatMessage({defaultMessage: 'Mon'}),
            tue: intl.formatMessage({defaultMessage: 'Tue'}),
            wed: intl.formatMessage({defaultMessage: 'Wed'}),
            thu: intl.formatMessage({defaultMessage: 'Thu'}),
            fri: intl.formatMessage({defaultMessage: 'Fri'}),
            sat: intl.formatMessage({defaultMessage: 'Sat'}),
            sun: intl.formatMessage({defaultMessage: 'Sun'}),
        };
        const editingItem = items.find((i) => i.key === editingKey);
        const isNew = Boolean(editingItem && !editingItem.serverId);
        return (
            <FormStack>
                <FormHeader>
                    <TooltipAboveModals title={intl.formatMessage({defaultMessage: 'Back to Routines list'})}>
                        <IconButton
                            icon={<Icon glyph={<ArrowLeftIcon/>}/>}
                            size='small'
                            onClick={closeForm}
                            aria-label={intl.formatMessage({defaultMessage: 'Back to Routines list'})}
                        />
                    </TooltipAboveModals>
                    <FormTitle>
                        {isNew ? (
                            <FormattedMessage defaultMessage='New Routine'/>
                        ) : (
                            <FormattedMessage defaultMessage='Edit Routine'/>
                        )}
                    </FormTitle>
                </FormHeader>
                {actionNotice}
                <TextInput
                    label={intl.formatMessage({defaultMessage: 'Title'})}
                    value={form.title}
                    onChange={(e) => updateForm({...form, title: e.target.value})}
                    message={fieldErrors.title}
                    {...(fieldErrors.title ? {messageTone: 'error' as const} : {})}
                />
                <TextArea
                    label={intl.formatMessage({defaultMessage: 'Instructions'})}
                    value={form.prompt}
                    onChange={(e) => updateForm({...form, prompt: e.target.value})}
                    rows={6}
                    message={fieldErrors.prompt}
                    {...(fieldErrors.prompt ? {messageTone: 'error' as const} : {})}
                />
                <div>
                    <FieldLabel><FormattedMessage defaultMessage='Days'/></FieldLabel>
                    <DaysRow
                        role='group'
                        aria-label={intl.formatMessage({defaultMessage: 'Days'})}
                    >
                        {WEEKDAYS.map((d) => (
                            <DayChip
                                key={d.labelId}
                                type='button'
                                $active={(form.days_of_week & d.bit) !== 0}
                                onClick={() => toggleDay(d.bit)}
                                aria-pressed={(form.days_of_week & d.bit) !== 0}
                            >
                                {dayLabels[d.labelId]}
                            </DayChip>
                        ))}
                    </DaysRow>
                    {fieldErrors.days_of_week && (
                        <FieldMessage
                            tone='error'
                            message={fieldErrors.days_of_week}
                        />
                    )}
                </div>
                <TextInput
                    label={intl.formatMessage({defaultMessage: 'Time (HH:MM)'})}
                    value={form.time_of_day}
                    onChange={(e) => updateForm({...form, time_of_day: e.target.value})}
                    message={fieldErrors.time_of_day}
                    {...(fieldErrors.time_of_day ? {messageTone: 'error' as const} : {})}
                />
                <TextInput
                    label={intl.formatMessage({defaultMessage: 'Timezone'})}
                    value={form.timezone}
                    onChange={(e) => updateForm({...form, timezone: e.target.value})}
                    message={fieldErrors.timezone}
                    {...(fieldErrors.timezone ? {messageTone: 'error' as const} : {})}
                />
                <Checkbox
                    id='routine-recurring'
                    checked={form.is_recurring}
                    onChange={(e) => updateForm({...form, is_recurring: e.target.checked})}
                >
                    <FormattedMessage defaultMessage='Recurring'/>
                </Checkbox>
                <Checkbox
                    id='routine-enabled'
                    checked={Boolean(form.enabled)}
                    onChange={(e) => updateForm({...form, enabled: e.target.checked})}
                >
                    <FormattedMessage defaultMessage='Enabled'/>
                </Checkbox>
            </FormStack>
        );
    }

    if (visibleItems.length === 0) {
        return (
            <Stack $fill={true}>
                {actionNotice}
                <EmptyFill>
                    <EmptyState
                        title={intl.formatMessage({defaultMessage: 'No Routines yet'})}
                        description={intl.formatMessage({defaultMessage: 'Create a Routine to run this agent on a schedule and deliver the result in a DM.'})}
                        titleLevel={3}
                        action={{
                            children: <FormattedMessage defaultMessage='Add Routine'/>,
                            emphasis: 'primary',
                            size: 'small',
                            onClick: openCreate,
                        }}
                    />
                </EmptyFill>
            </Stack>
        );
    }

    return (
        <Stack>
            {actionNotice}
            <Header>
                <Subtitle>
                    <FormattedMessage defaultMessage='Run an agent on a schedule.'/>
                </Subtitle>
                <Button
                    emphasis='tertiary'
                    size='small'
                    onClick={openCreate}
                >
                    <FormattedMessage defaultMessage='Add Routine'/>
                </Button>
            </Header>
            <List>
                {visibleItems.map((item) => (
                    <Row key={item.key}>
                        <RowMain>
                            <RowTitle>{item.fields.title || intl.formatMessage({defaultMessage: 'Untitled Routine'})}</RowTitle>
                            <RowMeta>
                                <FormattedMessage
                                    defaultMessage='{time} · {tz}{next}'
                                    values={{
                                        time: item.fields.time_of_day,
                                        tz: item.fields.timezone,
                                        next: item.nextRunAt ? intl.formatMessage(
                                            {defaultMessage: ' · next {when}'},
                                            {when: new Date(item.nextRunAt).toLocaleString()},
                                        ) : '',
                                    }}
                                />
                            </RowMeta>
                        </RowMain>
                        <RowActions>
                            <ToggleSwitch
                                checked={item.fields.enabled}
                                onChange={(to) => onToggleEnabled(item, to)}
                                ariaLabel={intl.formatMessage({defaultMessage: 'Enabled'})}
                                size='small'
                            />
                            <Button
                                emphasis='tertiary'
                                size='small'
                                onClick={() => openEdit(item)}
                            >
                                <FormattedMessage defaultMessage='Edit'/>
                            </Button>
                            <Button
                                emphasis='tertiary'
                                size='small'
                                onClick={() => setPendingDeleteKey(item.key)}
                            >
                                <FormattedMessage defaultMessage='Delete'/>
                            </Button>
                        </RowActions>
                    </Row>
                ))}
            </List>
            {pendingDeleteKey && (
                <ConfirmationDialog
                    title={<FormattedMessage defaultMessage='Delete Routine'/>}
                    message={<FormattedMessage defaultMessage='Delete this Routine? This cannot be undone.'/>}
                    confirmButtonText={<FormattedMessage defaultMessage='Delete'/>}
                    isDestructive={true}
                    onConfirm={confirmDelete}
                    onCancel={() => setPendingDeleteKey(null)}
                />
            )}
        </Stack>
    );
});

RoutinesTab.displayName = 'RoutinesTab';

export default RoutinesTab;
