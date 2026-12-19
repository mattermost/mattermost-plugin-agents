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
import {ToggleSwitch} from '@/components/toggle_switch';
import {Routine, RoutineInput} from '@/types';

import {
    Centered,
    DayChip,
    DaysRow,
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

export type RoutinesTabHandle = {
    /** Persist local draft creates/updates/deletes for the given agent ID. */
    flush: (agentId: string) => Promise<void>;

    /** Validate open form / pending drafts. Sets field messages; returns false when invalid. */
    validate: () => boolean;
};

type Props = {
    agentId: string | undefined;
    onDirtyChange: (dirty: boolean) => void;
};

type FormFields = RoutineInput & {enabled: boolean};

type FieldErrors = {
    title?: string;
    prompt?: string;
    time_of_day?: string;
    timezone?: string;
    days_of_week?: string;
};

type WorkingItem = {
    key: string;
    serverId?: string;
    updatedAt?: number;
    nextRunAt?: number;
    deleted: boolean;
    fields: FormFields;
};

const WEEKDAYS = [
    {bit: 2, labelId: 'mon'},
    {bit: 4, labelId: 'tue'},
    {bit: 8, labelId: 'wed'},
    {bit: 16, labelId: 'thu'},
    {bit: 32, labelId: 'fri'},
    {bit: 64, labelId: 'sat'},
    {bit: 1, labelId: 'sun'},
] as const;

let draftKeyCounter = 0;
const nextDraftKey = () => {
    draftKeyCounter += 1;
    return `draft-${Date.now()}-${draftKeyCounter}`;
};

const emptyForm = (deliveryUserId: string, timezone: string): FormFields => ({
    title: '',
    prompt: '',
    days_of_week: 62,
    time_of_day: '09:00',
    timezone: timezone || 'UTC',
    is_recurring: true,
    enabled: true,
    delivery_mode: 'dm',
    delivery_user_id: deliveryUserId,
    skill_ids: [],
});

const routineToFields = (r: Routine, fallbackUserId: string): FormFields => ({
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

const toInput = (fields: FormFields, updatedAt?: number): RoutineInput => ({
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
    ...(updatedAt !== undefined ? {updated_at: updatedAt} : {}),
});

const serializeItems = (items: WorkingItem[]): string => JSON.stringify(
    items.
        filter((item) => !item.deleted || Boolean(item.serverId)).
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

const fieldsEqual = (a: FormFields, b: FormFields): boolean => (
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

const collectFieldErrors = (fields: FormFields, intl: ReturnType<typeof useIntl>): FieldErrors => {
    const errs: FieldErrors = {};
    if (!fields.title.trim()) {
        errs.title = intl.formatMessage({defaultMessage: 'Title is required'});
    }
    if (!fields.prompt.trim()) {
        errs.prompt = intl.formatMessage({defaultMessage: 'Instructions are required'});
    }
    if (!fields.time_of_day.trim()) {
        errs.time_of_day = intl.formatMessage({defaultMessage: 'Time is required'});
    }
    if (!fields.timezone.trim()) {
        errs.timezone = intl.formatMessage({defaultMessage: 'Timezone is required'});
    }
    if (!fields.days_of_week) {
        errs.days_of_week = intl.formatMessage({defaultMessage: 'Select at least one day'});
    }
    return errs;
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
    const [formSnapshot, setFormSnapshot] = useState<FormFields | null>(null);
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
        setFormSnapshot(null);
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
                const errs = collectFieldErrors(formRef.current, intl);
                setFieldErrors(errs);
                return Object.keys(errs).length === 0;
            }
            for (const item of itemsRef.current) {
                if (item.deleted) {
                    continue;
                }
                const errs = collectFieldErrors(item.fields, intl);
                if (Object.keys(errs).length > 0) {
                    setEditingKey(item.key);
                    setForm(item.fields);
                    setFormSnapshot(item.fields);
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
                const errs = collectFieldErrors(fields, intl);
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
                setFormSnapshot(null);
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
                for (const item of working) {
                    if (item.deleted) {
                        if (item.serverId) {
                            await deleteAgentRoutine(flushAgentId, item.serverId);
                        }
                        continue;
                    }
                    if (!item.serverId) {
                        await createAgentRoutine(flushAgentId, toInput(item.fields));
                        continue;
                    }

                    const prior = baselineByKey.get(item.key);
                    const priorFields = prior?.fields;
                    const scheduleChanged = !priorFields || !fieldsEqual(
                        {...priorFields, enabled: item.fields.enabled},
                        item.fields,
                    );
                    if (scheduleChanged) {
                        await updateAgentRoutine(flushAgentId, item.serverId, toInput(item.fields, item.updatedAt));
                    }
                    if (!priorFields || priorFields.enabled !== item.fields.enabled) {
                        await setAgentRoutineEnabled(flushAgentId, item.serverId, Boolean(item.fields.enabled));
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
    }), [applyServerList, baseline, intl]);

    const syncFormToItems = (key: string, fields: FormFields) => {
        setItems((prev) => prev.map((item) => (item.key === key ? {...item, fields} : item)));
    };

    const openCreate = () => {
        const key = nextDraftKey();
        const fields = emptyForm(currentUserId, userTimezone);
        setItems((prev) => [...prev, {key, deleted: false, fields}]);
        setEditingKey(key);
        setForm(fields);
        setFormSnapshot(fields);
        setFieldErrors({});
        setActionFailed(false);
    };

    const openEdit = (item: WorkingItem) => {
        setEditingKey(item.key);
        setForm(item.fields);
        setFormSnapshot(item.fields);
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
        const snap = formSnapshot;
        const item = items.find((i) => i.key === key);
        if (item && !item.serverId && !form.title.trim() && !form.prompt.trim()) {
            setItems((prev) => prev.filter((i) => i.key !== key));
        } else if (item?.serverId && snap) {
            setItems((prev) => prev.map((i) => (i.key === key ? {...i, fields: snap} : i)));
        }
        setEditingKey(null);
        setFormSnapshot(null);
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
            setFormSnapshot(null);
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
                    <IconButton
                        icon={<Icon glyph={<ArrowLeftIcon/>}/>}
                        size='small'
                        onClick={closeForm}
                        aria-label={intl.formatMessage({defaultMessage: 'Back to Routines list'})}
                    />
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
                    messageTone={fieldErrors.title ? 'error' : undefined}
                />
                <TextArea
                    label={intl.formatMessage({defaultMessage: 'Instructions'})}
                    value={form.prompt}
                    onChange={(e) => updateForm({...form, prompt: e.target.value})}
                    rows={6}
                    message={fieldErrors.prompt}
                    messageTone={fieldErrors.prompt ? 'error' : undefined}
                />
                <div>
                    <FieldLabel><FormattedMessage defaultMessage='Days'/></FieldLabel>
                    <DaysRow
                        role='group'
                        aria-label={intl.formatMessage({defaultMessage: 'Days'})}
                        aria-invalid={Boolean(fieldErrors.days_of_week)}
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
                    messageTone={fieldErrors.time_of_day ? 'error' : undefined}
                />
                <TextInput
                    label={intl.formatMessage({defaultMessage: 'Timezone'})}
                    value={form.timezone}
                    onChange={(e) => updateForm({...form, timezone: e.target.value})}
                    message={fieldErrors.timezone}
                    messageTone={fieldErrors.timezone ? 'error' : undefined}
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
                    emphasis='primary'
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
