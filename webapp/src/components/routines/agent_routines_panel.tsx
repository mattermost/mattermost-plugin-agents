// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useEffect, useMemo, useRef, useState} from 'react';
import {FormattedMessage, useIntl} from 'react-intl';
import {useSelector} from 'react-redux';
import {
    CalendarOutlineIcon,
    ClockOutlineIcon,
    DotsHorizontalIcon,
    PencilOutlineIcon,
    PlayOutlineIcon,
    TrashCanOutlineIcon,
} from '@mattermost/compass-icons/components';

import {Button} from '@mattermost/compass-ui/components/button';
import {EmptyState} from '@mattermost/compass-ui/components/empty-state';
import {Icon} from '@mattermost/compass-ui/components/icon';
import {Modal} from '@mattermost/compass-ui/components/modal';
import {SectionNotice} from '@mattermost/compass-ui/components/section-notice';
import {Select} from '@mattermost/compass-ui/components/select';
import {Spinner} from '@mattermost/compass-ui/components/spinner';
import {GlobalState} from '@mattermost/types/store';

import {
    createAgentRoutine,
    deleteAgentRoutine,
    getAgents,
    listAgentRoutines,
    runAgentRoutine,
    setAgentRoutineEnabled,
    updateAgentRoutine,
} from '@/client';
import {AnimatedModalShell} from '@/components/animated_modal_shell';
import ConfirmationDialog from '@/components/confirmation_dialog';
import DotMenu, {DropdownMenuItem} from '@/components/dot_menu';
import {ToggleSwitch} from '@/components/toggle_switch';
import RoutineHistoryModal from '@/components/agents/tabs/routine_history_modal';
import RoutineStatusLabel from '@/components/agents/tabs/routine_status_label';
import {
    Centered,
    EmptyFill,
    Header,
    List,
    Row,
    RowActions,
    RowMain,
    RowMeta,
    RowSchedule,
    RowTitle,
    RowTitleLine,
    Stack,
    Subtitle,
} from '@/components/agents/tabs/routines_tab_styles';
import {
    MILITARY_TIME_PREF_KEY,
    WEEKDAYS,
    collectFieldErrors,
    emptyForm,
    formatScheduleSummary,
    normalizeTimeOfDay,
    routineToFields,
    toInput,
    type FieldErrors,
    type FormFields,
} from '@/components/agents/tabs/routines_tab_model';
import {Routine} from '@/types';
import {UserAgent} from '@/types/agents';
import {getPortalTarget} from '@/utils/dom';

import RoutineScheduleForm from './routine_schedule_form';

type ListItem = {
    id: string;
    agentId: string;
    agentName: string;
    updatedAt: number;
    nextRunAt: number;
    lastRunAt: number;
    lastStatus: string;
    lastSkipReason: string;
    fields: FormFields;
};

type EditorState =
    | {mode: 'create'; form: FormFields; baseline: FormFields; agentId: string}
    | {mode: 'edit'; id: string; agentId: string; updatedAt: number; form: FormFields; baseline: FormFields};

const toListItem = (r: Routine, agent: UserAgent, fallbackUserId: string): ListItem => ({
    id: r.id,
    agentId: agent.id,
    agentName: agent.displayName || agent.name,
    updatedAt: r.update_at,
    nextRunAt: r.next_run_at,
    lastRunAt: r.last_run_at,
    lastStatus: r.last_status || '',
    lastSkipReason: r.last_skip_reason || '',
    fields: routineToFields(r, fallbackUserId),
});

/**
 * Cross-agent agent-owned Routines list + CRUD for the product Routines view.
 */
const AgentRoutinesPanel = () => {
    const intl = useIntl();
    const currentUserId = useSelector((state: GlobalState) => state.entities.users.currentUserId);
    const useMilitaryTime = useSelector((state: GlobalState) =>
        state.entities.preferences?.myPreferences?.[MILITARY_TIME_PREF_KEY]?.value === 'true',
    );
    const userTimezone = useSelector((state: GlobalState) => {
        const user = state.entities.users.profiles[state.entities.users.currentUserId];
        const useAuto = user?.timezone?.useAutomaticTimezone === true || user?.timezone?.useAutomaticTimezone === 'true';
        return useAuto ?
            (user?.timezone?.automaticTimezone || 'UTC') :
            (user?.timezone?.manualTimezone || 'UTC');
    });

    const [agents, setAgents] = useState<UserAgent[]>([]);
    const [items, setItems] = useState<ListItem[]>([]);
    const [loading, setLoading] = useState(true);
    const [loadFailed, setLoadFailed] = useState(false);
    const [actionError, setActionError] = useState<string | null>(null);
    const [editor, setEditor] = useState<EditorState | null>(null);
    const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
    const [saving, setSaving] = useState(false);
    const [busyId, setBusyId] = useState<string | null>(null);
    const [pendingDelete, setPendingDelete] = useState<ListItem | null>(null);
    const [historyItem, setHistoryItem] = useState<ListItem | null>(null);
    const [discardOpen, setDiscardOpen] = useState(false);
    const mountedRef = useRef(true);
    const loadGenRef = useRef(0);

    const dayLabels: Record<(typeof WEEKDAYS)[number]['labelId'], string> = useMemo(() => ({
        mon: intl.formatMessage({defaultMessage: 'Mon'}),
        tue: intl.formatMessage({defaultMessage: 'Tue'}),
        wed: intl.formatMessage({defaultMessage: 'Wed'}),
        thu: intl.formatMessage({defaultMessage: 'Thu'}),
        fri: intl.formatMessage({defaultMessage: 'Fri'}),
        sat: intl.formatMessage({defaultMessage: 'Sat'}),
        sun: intl.formatMessage({defaultMessage: 'Sun'}),
    }), [intl]);

    const agentOptions = useMemo(
        () => agents.map((a) => ({value: a.id, label: a.displayName || a.name || a.id})),
        [agents],
    );

    const reload = useCallback(async () => {
        const gen = ++loadGenRef.current;
        setLoading(true);
        setLoadFailed(false);
        try {
            const {agents: listed} = await getAgents();
            const manageable = (listed ?? []).filter((a) => a.canManage === true);
            if (!mountedRef.current || gen !== loadGenRef.current) {
                return;
            }
            setAgents(manageable);

            const settled = await Promise.all(manageable.map(async (agent) => {
                try {
                    const list = await listAgentRoutines(agent.id);
                    return (list ?? []).map((r) => toListItem(r, agent, currentUserId));
                } catch {
                    // Fail closed for that agent only — managers may lose access mid-session.
                    return [] as ListItem[];
                }
            }));
            if (!mountedRef.current || gen !== loadGenRef.current) {
                return;
            }
            const merged = settled.flat().sort((a, b) => b.updatedAt - a.updatedAt);
            setItems(merged);
        } catch {
            if (mountedRef.current && gen === loadGenRef.current) {
                setLoadFailed(true);
            }
        } finally {
            if (mountedRef.current && gen === loadGenRef.current) {
                setLoading(false);
            }
        }
    }, [currentUserId]);

    useEffect(() => {
        mountedRef.current = true;
        reload();
        return () => {
            mountedRef.current = false;
        };
    }, [reload]);

    const listLocked = saving || Boolean(busyId);
    const editorDirty = Boolean(
        editor && JSON.stringify(toInput(editor.form)) !== JSON.stringify(toInput(editor.baseline)),
    );

    const openCreate = () => {
        if (listLocked || agents.length === 0) {
            return;
        }
        const fields = emptyForm(currentUserId, userTimezone);
        setActionError(null);
        setFieldErrors({});
        setDiscardOpen(false);
        setEditor({
            mode: 'create',
            agentId: agents[0].id,
            form: fields,
            baseline: {...fields, skill_ids: [...fields.skill_ids]},
        });
    };

    const openEdit = (item: ListItem) => {
        if (listLocked) {
            return;
        }
        const fields = {...item.fields, skill_ids: [...(item.fields.skill_ids ?? [])]};
        setActionError(null);
        setFieldErrors({});
        setDiscardOpen(false);
        setEditor({
            mode: 'edit',
            id: item.id,
            agentId: item.agentId,
            updatedAt: item.updatedAt,
            form: fields,
            baseline: {...fields, skill_ids: [...fields.skill_ids]},
        });
    };

    const requestCloseEditor = () => {
        if (saving) {
            return;
        }
        if (editorDirty) {
            setDiscardOpen(true);
            return;
        }
        setEditor(null);
        setFieldErrors({});
        setActionError(null);
    };

    const updateForm = (fields: FormFields) => {
        if (saving) {
            return;
        }
        setEditor((prev) => (prev ? {...prev, form: fields} : prev));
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
            return next;
        });
    };

    const saveEditor = async () => {
        if (!editor || saving) {
            return;
        }
        const errs = collectFieldErrors(editor.form, intl.formatMessage, useMilitaryTime);
        setFieldErrors(errs);
        if (Object.keys(errs).length > 0) {
            return;
        }
        const normalizedTime = normalizeTimeOfDay(editor.form.time_of_day) ?? editor.form.time_of_day.trim();
        const fields: FormFields = {
            ...editor.form,
            title: editor.form.title.trim(),
            prompt: editor.form.prompt.trim(),
            time_of_day: normalizedTime,
            timezone: editor.form.timezone.trim(),
        };
        setSaving(true);
        setActionError(null);
        try {
            if (editor.mode === 'create') {
                await createAgentRoutine(editor.agentId, toInput(fields));
            } else {
                await updateAgentRoutine(editor.agentId, editor.id, toInput(fields, editor.updatedAt));
            }
            if (!mountedRef.current) {
                return;
            }
            setEditor(null);
            setFieldErrors({});
            await reload();
        } catch (err: unknown) {
            const message = (typeof (err as {message?: unknown})?.message === 'string' ?
                (err as {message: string}).message :
                ''
            ).trim();
            if (mountedRef.current) {
                setActionError(message || intl.formatMessage({defaultMessage: 'Failed to save Routine. Please try again.'}));
            }
        } finally {
            if (mountedRef.current) {
                setSaving(false);
            }
        }
    };

    const onToggleEnabled = async (item: ListItem, enabled: boolean) => {
        if (listLocked) {
            return;
        }
        setBusyId(item.id);
        setActionError(null);
        const previous = item.fields.enabled;
        setItems((prev) => prev.map((row) => (
            row.id === item.id ? {...row, fields: {...row.fields, enabled}} : row
        )));
        try {
            const updated = await setAgentRoutineEnabled(item.agentId, item.id, enabled);
            if (!mountedRef.current) {
                return;
            }
            const agent = agents.find((a) => a.id === item.agentId);
            if (agent) {
                setItems((prev) => prev.map((row) => (
                    row.id === item.id ? toListItem(updated, agent, currentUserId) : row
                )));
            }
        } catch (err: unknown) {
            if (mountedRef.current) {
                setItems((prev) => prev.map((row) => (
                    row.id === item.id ? {...row, fields: {...row.fields, enabled: previous}} : row
                )));
                const message = (typeof (err as {message?: unknown})?.message === 'string' ?
                    (err as {message: string}).message :
                    ''
                ).trim();
                setActionError(message || intl.formatMessage({defaultMessage: 'Failed to update Routine. Please try again.'}));
            }
        } finally {
            if (mountedRef.current) {
                setBusyId(null);
            }
        }
    };

    const confirmDelete = async () => {
        if (!pendingDelete || listLocked) {
            return;
        }
        const item = pendingDelete;
        setPendingDelete(null);
        setBusyId(item.id);
        setActionError(null);
        try {
            await deleteAgentRoutine(item.agentId, item.id);
            if (mountedRef.current) {
                setItems((prev) => prev.filter((row) => row.id !== item.id));
            }
        } catch (err: unknown) {
            if (mountedRef.current) {
                const message = (typeof (err as {message?: unknown})?.message === 'string' ?
                    (err as {message: string}).message :
                    ''
                ).trim();
                setActionError(message || intl.formatMessage({defaultMessage: 'Failed to delete Routine. Please try again.'}));
            }
        } finally {
            if (mountedRef.current) {
                setBusyId(null);
            }
        }
    };

    const onRunNow = async (item: ListItem) => {
        if (listLocked) {
            return;
        }
        if (!item.fields.enabled) {
            setActionError(intl.formatMessage({defaultMessage: 'Enable the Routine before running it.'}));
            return;
        }
        setBusyId(item.id);
        setActionError(null);
        try {
            const updated = await runAgentRoutine(item.agentId, item.id);
            if (!mountedRef.current) {
                return;
            }
            const agent = agents.find((a) => a.id === item.agentId);
            if (agent) {
                setItems((prev) => prev.map((row) => (
                    row.id === item.id ? toListItem(updated, agent, currentUserId) : row
                )));
            }
        } catch (err: unknown) {
            if (mountedRef.current) {
                const message = (typeof (err as {message?: unknown})?.message === 'string' ?
                    (err as {message: string}).message :
                    ''
                ).trim();
                setActionError(message || intl.formatMessage({defaultMessage: 'Failed to run Routine. Please try again.'}));
            }
        } finally {
            if (mountedRef.current) {
                setBusyId(null);
            }
        }
    };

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

    return (
        <Stack $fill={items.length === 0}>
            {actionError && !editor && (
                <div role='alert'>
                    <SectionNotice
                        type='danger'
                        title={actionError}
                    />
                </div>
            )}
            {items.length === 0 ? (
                <EmptyFill>
                    <EmptyState
                        title={intl.formatMessage({defaultMessage: 'No agent Routines yet'})}
                        description={intl.formatMessage({defaultMessage: 'Create a Routine for an agent you manage. It will run that agent on a schedule.'})}
                        titleLevel={3}
                        action={{
                            children: <FormattedMessage defaultMessage='Add agent routine'/>,
                            emphasis: 'primary',
                            leadingIcon: <Icon glyph={<CalendarOutlineIcon/>}/>,
                            onClick: openCreate,
                            disabled: agents.length === 0 || listLocked,
                        }}
                    />
                </EmptyFill>
            ) : (
                <>
                    <Header>
                        <Subtitle>
                            <FormattedMessage defaultMessage='Schedules owned by agents you manage.'/>
                        </Subtitle>
                        <Button
                            emphasis='tertiary'
                            size='small'
                            leadingIcon={<Icon glyph={<CalendarOutlineIcon/>}/>}
                            onClick={openCreate}
                            disabled={agents.length === 0 || listLocked}
                        >
                            <FormattedMessage defaultMessage='Add agent routine'/>
                        </Button>
                    </Header>
                    <List>
                        {items.map((item) => (
                            <Row
                                key={item.id}
                                onClick={() => openEdit(item)}
                            >
                                <RowMain>
                                    <RowTitleLine>
                                        <RowTitle>{item.fields.title || intl.formatMessage({defaultMessage: 'Untitled Routine'})}</RowTitle>
                                        <RowSchedule>
                                            {item.agentName}
                                            {' · '}
                                            {formatScheduleSummary(
                                                item.fields.days_of_week,
                                                item.fields.time_of_day,
                                                item.fields.timezone,
                                                useMilitaryTime,
                                                intl.formatMessage,
                                                dayLabels,
                                                item.fields.recurrence,
                                                item.fields.month_week,
                                            )}
                                        </RowSchedule>
                                    </RowTitleLine>
                                    <RowMeta>
                                        <FormattedMessage
                                            defaultMessage='Last run: {last} · Next: {next}'
                                            values={{
                                                last: item.lastRunAt > 0 ? (
                                                    <>
                                                        {new Date(item.lastRunAt).toLocaleString()}
                                                        {(item.lastStatus === 'failed' || item.lastStatus === 'skipped') && (
                                                            <>
                                                                {' · '}
                                                                <RoutineStatusLabel
                                                                    status={item.lastStatus}
                                                                    skipReason={item.lastSkipReason}
                                                                />
                                                            </>
                                                        )}
                                                    </>
                                                ) : intl.formatMessage({defaultMessage: 'Never'}),
                                                next: item.nextRunAt > 0 ?
                                                    new Date(item.nextRunAt).toLocaleString() :
                                                    intl.formatMessage({defaultMessage: '—'}),
                                            }}
                                        />
                                    </RowMeta>
                                </RowMain>
                                <RowActions onClick={(e) => e.stopPropagation()}>
                                    <ToggleSwitch
                                        checked={item.fields.enabled}
                                        onChange={(to) => onToggleEnabled(item, to)}
                                        disabled={listLocked}
                                        ariaLabel={intl.formatMessage({defaultMessage: 'Enabled'})}
                                        size='small'
                                    />
                                    <DotMenu
                                        icon={<DotsHorizontalIcon/>}
                                        title={intl.formatMessage({defaultMessage: 'Routine actions'})}
                                        placement='bottom-end'
                                        disabled={listLocked}
                                        portal={false}
                                    >
                                        <DropdownMenuItem
                                            icon={<PencilOutlineIcon/>}
                                            label={<FormattedMessage defaultMessage='Edit'/>}
                                            onClick={() => openEdit(item)}
                                        />
                                        <DropdownMenuItem
                                            icon={<PlayOutlineIcon/>}
                                            label={<FormattedMessage defaultMessage='Run Routine now'/>}
                                            onClick={() => {
                                                onRunNow(item).catch(() => {
                                                    // Error is shown on the list notice.
                                                });
                                            }}
                                        />
                                        <DropdownMenuItem
                                            icon={<ClockOutlineIcon/>}
                                            label={<FormattedMessage defaultMessage='View run history'/>}
                                            onClick={() => setHistoryItem(item)}
                                        />
                                        <DropdownMenuItem
                                            icon={<TrashCanOutlineIcon/>}
                                            label={<FormattedMessage defaultMessage='Delete'/>}
                                            onClick={() => setPendingDelete(item)}
                                            destructive={true}
                                        />
                                    </DotMenu>
                                </RowActions>
                            </Row>
                        ))}
                    </List>
                </>
            )}

            <AnimatedModalShell
                show={Boolean(editor)}
                zIndex='var(--z-modal)'
                onBackdropClick={requestCloseEditor}
            >
                <Modal
                    open={Boolean(editor)}
                    size='medium'
                    title={editor?.mode === 'edit' ?
                        intl.formatMessage({defaultMessage: 'Edit agent routine'}) :
                        intl.formatMessage({defaultMessage: 'New agent routine'})
                    }
                    {...(editor?.mode === 'edit' ? {
                        subtitle: editor.form.title.trim() || intl.formatMessage({defaultMessage: 'Untitled Routine'}),
                        subtitlePlacement: 'beside' as const,
                    } : {})}
                    onClose={requestCloseEditor}
                    closeOnEscape={false}
                    closeLabel={intl.formatMessage({defaultMessage: 'Close'})}
                    footer={(
                        <>
                            <Button
                                emphasis='tertiary'
                                disabled={saving}
                                onClick={requestCloseEditor}
                            >
                                <FormattedMessage defaultMessage='Cancel'/>
                            </Button>
                            <Button
                                emphasis='primary'
                                disabled={saving || !editorDirty}
                                onClick={() => {
                                    saveEditor().catch(() => {
                                        // Error is shown in the modal notice.
                                    });
                                }}
                            >
                                <FormattedMessage defaultMessage='Save'/>
                            </Button>
                        </>
                    )}
                >
                    {editor && (
                        <RoutineScheduleForm
                            form={editor.form}
                            fieldErrors={fieldErrors}
                            saving={saving}
                            useMilitaryTime={useMilitaryTime}
                            userTimezone={userTimezone}
                            onChange={updateForm}
                            notice={actionError ? (
                                <div role='alert'>
                                    <SectionNotice
                                        type='danger'
                                        title={actionError}
                                    />
                                </div>
                            ) : null}
                            {...(editor.mode === 'create' ? {
                                agentPicker: (
                                    <Select
                                        label={intl.formatMessage({defaultMessage: 'Agent'})}
                                        value={editor.agentId}
                                        options={agentOptions}
                                        onChange={(value) => {
                                            if (typeof value === 'string' && value) {
                                                setEditor((prev) => (prev && prev.mode === 'create' ? {...prev, agentId: value} : prev));
                                            }
                                        }}
                                        disabled={saving}
                                        portalContainer={getPortalTarget()}
                                        listboxLabel={intl.formatMessage({defaultMessage: 'Agent'})}
                                    />
                                ),
                            } : {
                                agentPicker: (
                                    <Select
                                        label={intl.formatMessage({defaultMessage: 'Agent'})}
                                        value={editor.agentId}
                                        options={agentOptions}
                                        disabled={true}
                                        portalContainer={getPortalTarget()}
                                        listboxLabel={intl.formatMessage({defaultMessage: 'Agent'})}
                                    />
                                ),
                            })}
                        />
                    )}
                </Modal>
            </AnimatedModalShell>

            <ConfirmationDialog
                show={Boolean(pendingDelete)}
                title={<FormattedMessage defaultMessage='Delete Routine'/>}
                message={<FormattedMessage defaultMessage='Delete this Routine? This cannot be undone.'/>}
                confirmButtonText={<FormattedMessage defaultMessage='Delete'/>}
                isDestructive={true}
                confirmPending={Boolean(busyId)}
                onConfirm={() => {
                    confirmDelete().catch(() => {
                        // Error is shown on the list notice.
                    });
                }}
                onCancel={() => setPendingDelete(null)}
            />

            <ConfirmationDialog
                show={discardOpen}
                title={<FormattedMessage defaultMessage='Discard changes?'/>}
                message={<FormattedMessage defaultMessage='You have unsaved Routine changes. If you close now, those changes will be lost.'/>}
                confirmButtonText={<FormattedMessage defaultMessage='Discard'/>}
                isDestructive={true}
                onConfirm={() => {
                    setDiscardOpen(false);
                    setEditor(null);
                    setFieldErrors({});
                    setActionError(null);
                }}
                onCancel={() => setDiscardOpen(false)}
            />

            {historyItem && (
                <RoutineHistoryModal
                    show={Boolean(historyItem)}
                    agentId={historyItem.agentId}
                    routineId={historyItem.id}
                    routineTitle={historyItem.fields.title}
                    onClose={() => setHistoryItem(null)}
                />
            )}
        </Stack>
    );
};

export default AgentRoutinesPanel;
