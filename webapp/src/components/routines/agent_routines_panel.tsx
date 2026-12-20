// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useEffect, useMemo, useRef, useState} from 'react';
import {FormattedMessage, useIntl} from 'react-intl';
import {useSelector} from 'react-redux';
import {
    ClockOutlineIcon,
    DotsHorizontalIcon,
    PencilOutlineIcon,
    PlayOutlineIcon,
    TrashCanOutlineIcon,
} from '@mattermost/compass-icons/components';

import {Button} from '@mattermost/compass-ui/components/button';
import {EmptyState} from '@mattermost/compass-ui/components/empty-state';
import {Modal} from '@mattermost/compass-ui/components/modal';
import {SectionNotice} from '@mattermost/compass-ui/components/section-notice';
import {Select, type SelectOption} from '@mattermost/compass-ui/components/select';
import {Spinner} from '@mattermost/compass-ui/components/spinner';
import {UserAvatar} from '@mattermost/compass-ui/components/user-avatar';
import {GlobalState} from '@mattermost/types/store';

import {
    cancelAgentRoutineRun,
    createAgentRoutine,
    deleteAgentRoutine,
    getAgents,
    getProfilePictureUrl,
    listAgentRoutines,
    preflightAgentRoutine,
    runAgentRoutine,
    setAgentRoutineEnabled,
    updateAgentRoutine,
    type RoutinePreflightIssue,
} from '@/client';
import {AnimatedModalShell} from '@/components/animated_modal_shell';
import ConfirmationDialog from '@/components/confirmation_dialog';
import DotMenu, {DropdownMenuItem} from '@/components/dot_menu';
import {ToggleSwitch} from '@/components/toggle_switch';
import {RoutineCancelRunButton, useRoutineCancelRun} from '@/components/agents/tabs/routine_cancel_run';
import RoutineHistoryModal from '@/components/agents/tabs/routine_history_modal';
import RoutineRowRunMeta from '@/components/agents/tabs/routine_row_run_meta';
import {
    Centered,
    EmptyFill,
    List,
    Row,
    RowActions,
    RowMain,
    RowMeta,
    RowSchedule,
    RowTitle,
    RowTitleLine,
    Stack,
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

const agentAvatar = (agent: UserAgent, size: '16' | '24') => {
    const label = agent.displayName || agent.name || agent.id;
    const botUserID = agent.botUserID;
    return (
        <UserAvatar
            {...(botUserID ? {src: getProfilePictureUrl(botUserID, 0)} : {})}
            alt=''
            name={label}
            size={size}
        />
    );
};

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

export type AgentRoutinesCreateControls = {
    disabled: boolean;
    openCreate: () => void;
};

type AgentRoutinesPanelProps = {

    /** Lets the page host a primary Add in the header (Skills-style). */
    onCreateControlsChange?: (controls: AgentRoutinesCreateControls | null) => void;
};

/**
 * Cross-agent agent-owned Routines list + CRUD for the product Routines view.
 */
const AgentRoutinesPanel = ({onCreateControlsChange}: AgentRoutinesPanelProps) => {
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
    const [preflightIssues, setPreflightIssues] = useState<RoutinePreflightIssue[]>([]);
    const [saveAnywayOpen, setSaveAnywayOpen] = useState(false);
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

    // Compass Select exposes option.leadingVisual for rows, but the closed
    // trigger only takes leadingIcon (icon-oriented). Mirror the selected
    // agent's avatar into leadingIcon so both surfaces show it.
    const agentOptions = useMemo((): SelectOption[] => (
        agents.map((a) => ({
            value: a.id,
            label: a.displayName || a.name || a.id,
            leadingVisual: agentAvatar(a, '24'),
        }))
    ), [agents]);

    const selectedAgent = useMemo(
        () => (editor ? agents.find((a) => a.id === editor.agentId) : null),
        [agents, editor],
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

    // Quiet refresh while any Routine is running so the spinner clears without a full-list flash.
    const hasRunning = items.some((row) => row.lastStatus === 'running');
    useEffect(() => {
        if (!hasRunning || agents.length === 0) {
            return function noop() { /* no poll */ };
        }
        const tick = async () => {
            try {
                const settled = await Promise.all(agents.map(async (agent) => {
                    try {
                        const list = await listAgentRoutines(agent.id);
                        return (list ?? []).map((r) => toListItem(r, agent, currentUserId));
                    } catch {
                        return [] as ListItem[];
                    }
                }));
                if (mountedRef.current) {
                    setItems(settled.flat().sort((a, b) => b.updatedAt - a.updatedAt));
                }
            } catch {
                // Best effort — keep showing Running until the next successful tick or remount.
            }
        };
        const id = window.setInterval(() => {
            tick().catch(() => { /* ignore */ });
        }, 3000);
        return () => window.clearInterval(id);
    }, [hasRunning, agents, currentUserId]);

    const cancelRunFlow = useRoutineCancelRun({
        cancelRun: (target: {id: string; agentId: string; title: string}) => cancelAgentRoutineRun(target.agentId, target.id),
        onCanceled: (target, updated) => {
            const agent = agents.find((a) => a.id === target.agentId);
            if (agent) {
                setItems((prev) => prev.map((row) => (
                    row.id === target.id ? toListItem(updated, agent, currentUserId) : row
                )));
            }
        },
        onError: setActionError,
        setBusyId,
        busy: Boolean(busyId),
        isMounted: () => mountedRef.current,
    });

    const listLocked = saving || Boolean(busyId);
    const editorDirty = Boolean(
        editor && JSON.stringify(toInput(editor.form)) !== JSON.stringify(toInput(editor.baseline)),
    );

    const openCreate = useCallback(() => {
        if (listLocked || agents.length === 0) {
            return;
        }
        const fields = emptyForm(currentUserId, userTimezone);
        setActionError(null);
        setFieldErrors({});
        setPreflightIssues([]);
        setSaveAnywayOpen(false);
        setDiscardOpen(false);
        setEditor({
            mode: 'create',
            agentId: agents[0].id,
            form: fields,
            baseline: {...fields, skill_ids: [...fields.skill_ids]},
        });
    }, [listLocked, agents, currentUserId, userTimezone]);

    const createDisabled = loading || loadFailed || agents.length === 0 || listLocked;

    useEffect(() => {
        if (!onCreateControlsChange) {
            return;
        }
        if (loading || loadFailed) {
            onCreateControlsChange(null);
            return;
        }
        onCreateControlsChange({disabled: createDisabled, openCreate});
    }, [onCreateControlsChange, loading, loadFailed, createDisabled, openCreate]);

    useEffect(() => {
        return () => {
            onCreateControlsChange?.(null);
        };
    }, [onCreateControlsChange]);

    const openEdit = (item: ListItem) => {
        if (listLocked) {
            return;
        }
        const fields = {...item.fields, skill_ids: [...(item.fields.skill_ids ?? [])]};
        setActionError(null);
        setFieldErrors({});
        setPreflightIssues([]);
        setSaveAnywayOpen(false);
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
        setPreflightIssues([]);
        setSaveAnywayOpen(false);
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

    const persistEditor = async (fields: FormFields) => {
        if (!editor) {
            return;
        }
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
            setPreflightIssues([]);
            setSaveAnywayOpen(false);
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

    const saveEditor = async (opts?: {skipPreflight?: boolean}) => {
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

        if (!opts?.skipPreflight) {
            setSaving(true);
            setActionError(null);
            try {
                const result = await preflightAgentRoutine(editor.agentId, {
                    prompt: fields.prompt,
                    skill_ids: fields.skill_ids ?? [],
                    delivery_user_id: fields.delivery_user_id || currentUserId,
                    acting_user_id: fields.acting_user_id || '',
                });
                if (!mountedRef.current) {
                    return;
                }
                const issues = result.issues ?? [];
                setPreflightIssues(issues);
                const blockers = issues.filter((issue) => issue.blocking);
                if (blockers.length > 0) {
                    setSaveAnywayOpen(true);
                    return;
                }
            } catch (err: unknown) {
                // Fail open on preflight transport errors — still allow Save.
                if (mountedRef.current) {
                    setPreflightIssues([{
                        code: 'check_failed',
                        message: intl.formatMessage({defaultMessage: 'Could not validate instructions against auto-run tools. You can still save.'}),
                        blocking: false,
                    }]);
                }
            } finally {
                if (mountedRef.current) {
                    setSaving(false);
                }
            }
        }

        await persistEditor(fields);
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
                    />
                </EmptyFill>
            ) : (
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
                                    <RoutineRowRunMeta
                                        lastRunAt={item.lastRunAt}
                                        lastStatus={item.lastStatus}
                                        lastSkipReason={item.lastSkipReason}
                                        nextRunAt={item.nextRunAt}
                                    />
                                </RowMeta>
                            </RowMain>
                            <RowActions onClick={(e) => e.stopPropagation()}>
                                {item.lastStatus === 'running' && (
                                    <RoutineCancelRunButton
                                        disabled={listLocked}
                                        onClick={() => {
                                            setActionError(null);
                                            cancelRunFlow.requestCancel({id: item.id, agentId: item.agentId, title: item.fields.title});
                                        }}
                                    />
                                )}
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
                            notice={(actionError || preflightIssues.length > 0) ? (
                                <div role='alert'>
                                    {actionError && (
                                        <SectionNotice
                                            type='danger'
                                            title={actionError}
                                        />
                                    )}
                                    {preflightIssues.length > 0 && (
                                        <SectionNotice
                                            type={preflightIssues.some((issue) => issue.blocking) ? 'danger' : 'info'}
                                            title={intl.formatMessage({defaultMessage: 'Silent run check'})}
                                            description={preflightIssues.map((issue) => issue.message).join(' ')}
                                        />
                                    )}
                                </div>
                            ) : null}
                            {...(editor.mode === 'create' ? {
                                agentPicker: (
                                    <Select
                                        label={intl.formatMessage({defaultMessage: 'Agent'})}
                                        value={editor.agentId}
                                        options={agentOptions}
                                        {...(selectedAgent ? {leadingIcon: agentAvatar(selectedAgent, '16')} : {})}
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
                                        {...(selectedAgent ? {leadingIcon: agentAvatar(selectedAgent, '16')} : {})}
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
                    setPreflightIssues([]);
                    setSaveAnywayOpen(false);
                }}
                onCancel={() => setDiscardOpen(false)}
            />

            <ConfirmationDialog
                show={saveAnywayOpen}
                title={<FormattedMessage defaultMessage='Save anyway?'/>}
                message={<FormattedMessage defaultMessage='These instructions may need Ask Every Time or missing tools at fire time, so silent runs can fail. Save anyway?'/>}
                confirmButtonText={<FormattedMessage defaultMessage='Save anyway'/>}
                confirmPending={saving}
                onConfirm={() => {
                    setSaveAnywayOpen(false);
                    saveEditor({skipPreflight: true}).catch(() => {
                        // Error is shown in the modal notice.
                    });
                }}
                onCancel={() => setSaveAnywayOpen(false)}
            />

            {cancelRunFlow.dialog}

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
