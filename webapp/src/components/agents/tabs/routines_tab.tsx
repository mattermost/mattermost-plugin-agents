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
import {Combobox} from '@mattermost/compass-ui/components/combobox';
import {EmptyState} from '@mattermost/compass-ui/components/empty-state';
import {FieldMessage} from '@mattermost/compass-ui/components/field-message';
import {Icon} from '@mattermost/compass-ui/components/icon';
import {Modal} from '@mattermost/compass-ui/components/modal';
import {SectionNotice} from '@mattermost/compass-ui/components/section-notice';
import {SegmentedControl} from '@mattermost/compass-ui/components/segmented-control';
import {Select} from '@mattermost/compass-ui/components/select';
import {Spinner} from '@mattermost/compass-ui/components/spinner';
import {TextArea} from '@mattermost/compass-ui/components/text-area';
import {TextInput} from '@mattermost/compass-ui/components/text-input';
import {GlobalState} from '@mattermost/types/store';

import {
    cancelAgentRoutineRun,
    createAgentRoutine,
    deleteAgentRoutine,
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
import {Routine} from '@/types';
import {getPortalTarget} from '@/utils/dom';

import {RoutineCancelRunButton, useRoutineCancelRun} from './routine_cancel_run';
import RoutineHistoryModal from './routine_history_modal';
import RoutineRowRunMeta from './routine_row_run_meta';

import {
    Centered,
    CustomRecurrence,
    DayChip,
    DaysRow,
    EmptyFill,
    FieldLabel,
    FormStack,
    Header,
    List,
    Row,
    RowActions,
    RowMain,
    RowMeta,
    RowSchedule,
    RowTitle,
    RowTitleLine,
    ScheduleRow,
    ScheduleTime,
    ScheduleTimezone,
    Stack,
    Subtitle,
    TimeField,
    TimeFieldControl,
    TimeFieldIcon,
    TimeFieldInput,
    TimeFieldMeridiem,
} from './routines_tab_styles';
import {
    MILITARY_TIME_PREF_KEY,
    RECURRENCE_CUSTOM,
    RECURRENCE_DAILY,
    RECURRENCE_MONTHLY,
    RECURRENCE_ONCE,
    RECURRENCE_WEEKDAYS,
    RECURRENCE_WEEKLY,
    WEEKDAYS,
    applyMeridiem,
    applyRecurrencePreset,
    collectFieldErrors,
    emptyForm,
    formatMonthWeekOrdinal,
    formatScheduleSummary,
    formatTimeFieldValue,
    getMeridiem,
    isValidTimeOfDay,
    isValidTimezone,
    listTimezoneOptions,
    normalizeTimeOfDay,
    parseTimeFieldValue,
    routineToFields,
    toInput,
    todayMonthWeek,
    todayWeekdayBit,
    type FieldErrors,
    type FormFields,
    type Meridiem,
} from './routines_tab_model';

type ListItem = {
    id: string;
    updatedAt: number;
    nextRunAt: number;
    lastRunAt: number;
    lastStatus: string;
    lastSkipReason: string;
    fields: FormFields;
};

const toListItem = (r: Routine, fallbackUserId: string): ListItem => ({
    id: r.id,
    updatedAt: r.update_at,
    nextRunAt: r.next_run_at,
    lastRunAt: r.last_run_at,
    lastStatus: r.last_status || '',
    lastSkipReason: r.last_skip_reason || '',
    fields: routineToFields(r, fallbackUserId),
});

type EditorState =
    | {mode: 'create'; form: FormFields; baseline: FormFields}
    | {mode: 'edit'; id: string; updatedAt: number; form: FormFields; baseline: FormFields};

type Props = {
    agentId: string | undefined;
};

/**
 * Agent-editor Routines list + create/edit dialog.
 *
 * Create/edit uses a Compass Modal stacked with `--z-confirm-modal` so it sits
 * above the agent settings modal when the editor was opened from chat
 * (known nested-modal; ConfirmationDialog uses the same stack).
 */
const RoutinesTab = ({agentId}: Props) => {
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

    const [items, setItems] = useState<ListItem[]>([]);
    const [loading, setLoading] = useState(Boolean(agentId));
    const [loadFailed, setLoadFailed] = useState(false);
    const [actionError, setActionError] = useState<string | null>(null);
    const [editor, setEditor] = useState<EditorState | null>(null);
    const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
    const [saving, setSaving] = useState(false);
    const [busyId, setBusyId] = useState<string | null>(null);
    const [pendingDeleteId, setPendingDeleteId] = useState<string | null>(null);
    const [historyItem, setHistoryItem] = useState<ListItem | null>(null);
    const [discardOpen, setDiscardOpen] = useState(false);
    const [preflightIssues, setPreflightIssues] = useState<RoutinePreflightIssue[]>([]);
    const [saveAnywayOpen, setSaveAnywayOpen] = useState(false);
    const mountedRef = useRef(true);
    const loadGenRef = useRef(0);

    const canManage = Boolean(agentId);
    const dayLabels: Record<(typeof WEEKDAYS)[number]['labelId'], string> = useMemo(() => ({
        mon: intl.formatMessage({defaultMessage: 'Mon'}),
        tue: intl.formatMessage({defaultMessage: 'Tue'}),
        wed: intl.formatMessage({defaultMessage: 'Wed'}),
        thu: intl.formatMessage({defaultMessage: 'Thu'}),
        fri: intl.formatMessage({defaultMessage: 'Fri'}),
        sat: intl.formatMessage({defaultMessage: 'Sat'}),
        sun: intl.formatMessage({defaultMessage: 'Sun'}),
    }), [intl]);
    const dayLabelsLong: Record<(typeof WEEKDAYS)[number]['labelId'], string> = useMemo(() => ({
        mon: intl.formatMessage({defaultMessage: 'Monday'}),
        tue: intl.formatMessage({defaultMessage: 'Tuesday'}),
        wed: intl.formatMessage({defaultMessage: 'Wednesday'}),
        thu: intl.formatMessage({defaultMessage: 'Thursday'}),
        fri: intl.formatMessage({defaultMessage: 'Friday'}),
        sat: intl.formatMessage({defaultMessage: 'Saturday'}),
        sun: intl.formatMessage({defaultMessage: 'Sunday'}),
    }), [intl]);

    const applyServerList = useCallback((list: Routine[]) => {
        setItems((list ?? []).map((r) => toListItem(r, currentUserId)));
    }, [currentUserId]);

    const reload = useCallback(async () => {
        if (!agentId) {
            setItems([]);
            setLoading(false);
            setLoadFailed(false);
            return;
        }
        const gen = ++loadGenRef.current;
        setLoading(true);
        setLoadFailed(false);
        try {
            const list = await listAgentRoutines(agentId);
            if (!mountedRef.current || gen !== loadGenRef.current) {
                return;
            }
            applyServerList(list);
        } catch {
            if (mountedRef.current && gen === loadGenRef.current) {
                setLoadFailed(true);
            }
        } finally {
            if (mountedRef.current && gen === loadGenRef.current) {
                setLoading(false);
            }
        }
    }, [agentId, applyServerList]);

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
        if (!agentId || !hasRunning) {
            return function noop() { /* no poll */ };
        }
        const tick = async () => {
            try {
                const list = await listAgentRoutines(agentId);
                if (mountedRef.current) {
                    applyServerList(list);
                }
            } catch {
                // Best effort — keep showing Running until the next successful tick or remount.
            }
        };
        const id = window.setInterval(() => {
            tick().catch(() => { /* ignore */ });
        }, 3000);
        return () => window.clearInterval(id);
    }, [agentId, hasRunning, applyServerList]);

    const cancelRunFlow = useRoutineCancelRun({
        cancelRun: (target) => cancelAgentRoutineRun(agentId ?? '', target.id),
        onCanceled: (target, updated) => setItems((prev) => prev.map((row) => (
            row.id === target.id ? toListItem(updated, currentUserId) : row
        ))),
        onError: setActionError,
        setBusyId,
        busy: Boolean(busyId),
        isMounted: () => mountedRef.current,
    });

    const editorDirty = Boolean(
        editor && JSON.stringify(toInput(editor.form)) !== JSON.stringify(toInput(editor.baseline)),
    );

    const openCreate = () => {
        if (!canManage || saving || busyId) {
            return;
        }
        const fields = emptyForm(currentUserId, userTimezone);
        setActionError(null);
        setFieldErrors({});
        setDiscardOpen(false);
        setEditor({mode: 'create', form: fields, baseline: {...fields, skill_ids: [...fields.skill_ids]}});
    };

    const openEdit = (item: ListItem) => {
        if (saving || busyId) {
            return;
        }
        const fields = {
            ...item.fields,
            skill_ids: [...(item.fields.skill_ids ?? [])],
        };
        setActionError(null);
        setFieldErrors({});
        setDiscardOpen(false);
        setEditor({
            mode: 'edit',
            id: item.id,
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

    const confirmDiscard = () => {
        setDiscardOpen(false);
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
            if (isValidTimeOfDay(fields.time_of_day)) {
                delete next.time_of_day;
            }
            if (isValidTimezone(fields.timezone)) {
                delete next.timezone;
            }
            if (fields.days_of_week) {
                delete next.days_of_week;
            }
            return next;
        });
    };

    const toggleDay = (bit: number) => {
        if (!editor || saving) {
            return;
        }
        const next = editor.form.days_of_week & bit ? editor.form.days_of_week & ~bit : editor.form.days_of_week | bit;
        updateForm({...editor.form, days_of_week: next || bit});
    };

    const recurrenceOptions = useMemo(() => {
        const tz = editor?.form.timezone || userTimezone || 'UTC';
        const todayBit = todayWeekdayBit(tz);
        const todayDay = WEEKDAYS.find((d) => d.bit === todayBit);
        const todayName = todayDay ? dayLabelsLong[todayDay.labelId] : '';
        const nth = formatMonthWeekOrdinal(todayMonthWeek(tz), intl.formatMessage);
        return [
            {value: RECURRENCE_ONCE, label: intl.formatMessage({defaultMessage: 'Does not repeat'})},
            {value: RECURRENCE_WEEKDAYS, label: intl.formatMessage({defaultMessage: 'Weekdays (Mon - Fri)'})},
            {value: RECURRENCE_DAILY, label: intl.formatMessage({defaultMessage: 'Daily'})},
            {
                value: RECURRENCE_WEEKLY,
                label: todayName ?
                    intl.formatMessage({defaultMessage: 'Weekly on {day}'}, {day: todayName}) :
                    intl.formatMessage({defaultMessage: 'Weekly'}),
            },
            {
                value: RECURRENCE_MONTHLY,
                label: todayName ?
                    intl.formatMessage(
                        {defaultMessage: 'Monthly on the {nth} {day}'},
                        {nth, day: todayName},
                    ) :
                    intl.formatMessage({defaultMessage: 'Monthly'}),
            },
            {value: RECURRENCE_CUSTOM, label: intl.formatMessage({defaultMessage: 'Custom…'})},
        ];
    }, [dayLabelsLong, editor?.form.timezone, intl, userTimezone]);

    const timezoneOptions = useMemo(
        () => listTimezoneOptions(editor?.form.timezone || userTimezone),
        [editor?.form.timezone, userTimezone],
    );

    const persistEditor = async (fields: FormFields) => {
        if (!editor || !agentId) {
            return;
        }
        setSaving(true);
        setActionError(null);
        try {
            if (editor.mode === 'create') {
                await createAgentRoutine(agentId, toInput(fields));
            } else {
                await updateAgentRoutine(agentId, editor.id, toInput(fields, editor.updatedAt));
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
        if (!editor || !agentId || saving) {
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
                const result = await preflightAgentRoutine(agentId, {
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
                if (issues.some((issue) => issue.blocking)) {
                    setSaveAnywayOpen(true);
                    return;
                }
            } catch {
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
        if (!agentId || saving || busyId) {
            return;
        }
        setBusyId(item.id);
        setActionError(null);
        const previous = item.fields.enabled;
        setItems((prev) => prev.map((row) => (
            row.id === item.id ? {...row, fields: {...row.fields, enabled}} : row
        )));
        try {
            const updated = await setAgentRoutineEnabled(agentId, item.id, enabled);
            if (!mountedRef.current) {
                return;
            }
            setItems((prev) => prev.map((row) => (
                row.id === item.id ? toListItem(updated, currentUserId) : row
            )));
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
        if (!pendingDeleteId || !agentId || saving || busyId) {
            return;
        }
        const id = pendingDeleteId;
        setPendingDeleteId(null);
        setBusyId(id);
        setActionError(null);
        try {
            await deleteAgentRoutine(agentId, id);
            if (mountedRef.current) {
                setItems((prev) => prev.filter((row) => row.id !== id));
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
        if (!agentId || saving || busyId) {
            return;
        }
        if (!item.fields.enabled) {
            setActionError(intl.formatMessage({defaultMessage: 'Enable the Routine before running it.'}));
            return;
        }
        setBusyId(item.id);
        setActionError(null);
        try {
            const updated = await runAgentRoutine(agentId, item.id);
            if (!mountedRef.current) {
                return;
            }
            setItems((prev) => prev.map((row) => (
                row.id === item.id ? toListItem(updated, currentUserId) : row
            )));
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

    const listLocked = saving || Boolean(busyId);
    const addDisabled = !canManage || listLocked;

    const emptyDescription = canManage ?
        intl.formatMessage({defaultMessage: 'Create a Routine to run this agent on a schedule. Successful runs stay silent; failures and skips notify the delivery user by DM.'}) :
        intl.formatMessage({defaultMessage: 'Save the agent first, then add Routines from this tab.'});

    const formBody = editor && (
        <FormStack>
            {(actionError || preflightIssues.length > 0) && (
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
            )}
            <TextInput
                label={intl.formatMessage({defaultMessage: 'Title'})}
                value={editor.form.title}
                onChange={(e) => updateForm({...editor.form, title: e.target.value})}
                disabled={saving}
                message={fieldErrors.title}
                {...(fieldErrors.title ? {messageTone: 'error' as const} : {})}
            />
            <TextArea
                label={intl.formatMessage({defaultMessage: 'Instructions'})}
                value={editor.form.prompt}
                onChange={(e) => updateForm({...editor.form, prompt: e.target.value})}
                disabled={saving}
                rows={6}
                message={fieldErrors.prompt}
                {...(fieldErrors.prompt ? {messageTone: 'error' as const} : {})}
            />
            <ScheduleRow>
                <ScheduleTime>
                    <FieldLabel id='routine-time-label'>
                        <FormattedMessage defaultMessage='Time'/>
                    </FieldLabel>
                    <TimeField>
                        <TimeFieldControl
                            $invalid={Boolean(fieldErrors.time_of_day)}
                            $disabled={saving}
                            $withMeridiem={!useMilitaryTime}
                        >
                            <TimeFieldIcon aria-hidden={true}>
                                <Icon
                                    size='16'
                                    glyph={<ClockOutlineIcon/>}
                                />
                            </TimeFieldIcon>
                            <TimeFieldInput
                                type={useMilitaryTime ? 'time' : 'text'}
                                {...(useMilitaryTime ? {} : {inputMode: 'numeric' as const})}
                                aria-labelledby='routine-time-label'
                                {...(fieldErrors.time_of_day ? {'aria-invalid': true as const} : {})}
                                value={formatTimeFieldValue(editor.form.time_of_day, useMilitaryTime)}
                                placeholder={useMilitaryTime ? 'HH:MM' : 'H:MM'}
                                disabled={saving}
                                onChange={(e) => {
                                    const next = parseTimeFieldValue(
                                        e.target.value,
                                        useMilitaryTime,
                                        getMeridiem(editor.form.time_of_day),
                                    );
                                    if (next) {
                                        updateForm({...editor.form, time_of_day: next});
                                        return;
                                    }

                                    // Keep typing free-form until blur/save validates.
                                    updateForm({...editor.form, time_of_day: e.target.value});
                                }}
                            />
                            {!useMilitaryTime && (
                                <TimeFieldMeridiem>
                                    <SegmentedControl
                                        role='radiogroup'
                                        size='small'
                                        aria-label={intl.formatMessage({defaultMessage: 'AM or PM'})}
                                        value={getMeridiem(editor.form.time_of_day)}
                                        onChange={(key) => updateForm({
                                            ...editor.form,
                                            time_of_day: applyMeridiem(editor.form.time_of_day, key as Meridiem),
                                        })}
                                        options={[
                                            {
                                                key: 'am',
                                                label: intl.formatMessage({defaultMessage: 'AM'}),
                                                disabled: saving,
                                            },
                                            {
                                                key: 'pm',
                                                label: intl.formatMessage({defaultMessage: 'PM'}),
                                                disabled: saving,
                                            },
                                        ]}
                                    />
                                </TimeFieldMeridiem>
                            )}
                        </TimeFieldControl>
                        {fieldErrors.time_of_day && (
                            <FieldMessage
                                tone='error'
                                message={fieldErrors.time_of_day}
                            />
                        )}
                    </TimeField>
                </ScheduleTime>
                <ScheduleTimezone>
                    <FieldLabel id='routine-timezone-label'>
                        <FormattedMessage defaultMessage='Timezone'/>
                    </FieldLabel>
                    <TimeField>
                        <Combobox
                            size='medium'
                            aria-label={intl.formatMessage({defaultMessage: 'Timezone'})}
                            value={editor.form.timezone}
                            options={timezoneOptions}
                            onChange={(value) => {
                                if (typeof value === 'string' && value) {
                                    updateForm({...editor.form, timezone: value});
                                }
                            }}
                            filter={true}
                            disabled={saving}
                            portalContainer={getPortalTarget()}
                            listboxLabel={intl.formatMessage({defaultMessage: 'Timezone'})}
                            emptyMessage={intl.formatMessage({defaultMessage: 'No timezones match'})}
                            message={fieldErrors.timezone}
                            {...(fieldErrors.timezone ? {messageTone: 'error' as const, invalid: true as const} : {})}
                        />
                    </TimeField>
                </ScheduleTimezone>
            </ScheduleRow>
            <Select
                label={intl.formatMessage({defaultMessage: 'Repeat'})}
                value={editor.form.recurrence || RECURRENCE_WEEKDAYS}
                options={recurrenceOptions}
                onChange={(value) => updateForm(applyRecurrencePreset(editor.form, value))}
                disabled={saving}
                portalContainer={getPortalTarget()}
                listboxLabel={intl.formatMessage({defaultMessage: 'Repeat'})}
            />
            {editor.form.recurrence === RECURRENCE_CUSTOM && (
                <CustomRecurrence>
                    <div>
                        <FieldLabel><FormattedMessage defaultMessage='Days'/></FieldLabel>
                        <DaysRow
                            role='group'
                            aria-label={intl.formatMessage({defaultMessage: 'Days'})}
                        >
                            {WEEKDAYS.map((d) => {
                                const active = (editor.form.days_of_week & d.bit) !== 0;
                                return (
                                    <DayChip
                                        key={d.labelId}
                                        type='button'
                                        $active={active}
                                        $invalid={Boolean(fieldErrors.days_of_week)}
                                        aria-pressed={active}
                                        aria-label={dayLabelsLong[d.labelId]}
                                        disabled={saving}
                                        onClick={() => toggleDay(d.bit)}
                                    >
                                        {dayLabels[d.labelId]}
                                    </DayChip>
                                );
                            })}
                        </DaysRow>
                        {fieldErrors.days_of_week && (
                            <FieldMessage
                                tone='error'
                                message={fieldErrors.days_of_week}
                            />
                        )}
                    </div>
                    <TextInput
                        label={intl.formatMessage({defaultMessage: 'Repeat every (weeks)'})}
                        type='number'
                        min={1}
                        max={365}
                        value={String(editor.form.recurrence_interval || 1)}
                        onChange={(e) => {
                            const n = Number(e.target.value);
                            updateForm({
                                ...editor.form,
                                recurrence_interval: Number.isFinite(n) && n >= 1 ? Math.min(365, Math.floor(n)) : 1,
                            });
                        }}
                        disabled={saving}
                    />
                </CustomRecurrence>
            )}
        </FormStack>
    );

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
                        title={intl.formatMessage({defaultMessage: 'No Routines yet'})}
                        description={emptyDescription}
                        titleLevel={3}
                        action={{
                            children: <FormattedMessage defaultMessage='Add routine'/>,
                            emphasis: 'primary',
                            leadingIcon: <Icon glyph={<CalendarOutlineIcon/>}/>,
                            onClick: openCreate,
                            disabled: addDisabled,
                        }}
                    />
                </EmptyFill>
            ) : (
                <>
                    <Header>
                        <Subtitle>
                            <FormattedMessage defaultMessage='Run an agent on a schedule.'/>
                        </Subtitle>
                        <Button
                            emphasis='tertiary'
                            size='small'
                            leadingIcon={<Icon glyph={<CalendarOutlineIcon/>}/>}
                            onClick={openCreate}
                            disabled={addDisabled}
                        >
                            <FormattedMessage defaultMessage='Add routine'/>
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
                                <RowActions
                                    onClick={(e) => e.stopPropagation()}
                                >
                                    {item.lastStatus === 'running' && (
                                        <RoutineCancelRunButton
                                            disabled={listLocked}
                                            onClick={() => {
                                                setActionError(null);
                                                cancelRunFlow.requestCancel({id: item.id, title: item.fields.title});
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
                                            onClick={() => setPendingDeleteId(item.id)}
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
                zIndex='var(--z-confirm-modal)'
                onBackdropClick={requestCloseEditor}
            >
                <Modal
                    open={Boolean(editor)}
                    size='medium'
                    title={editor?.mode === 'edit' ?
                        intl.formatMessage({defaultMessage: 'Edit routine'}) :
                        intl.formatMessage({defaultMessage: 'New routine'})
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
                    {formBody}
                </Modal>
            </AnimatedModalShell>

            <ConfirmationDialog
                show={Boolean(pendingDeleteId)}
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
                onCancel={() => setPendingDeleteId(null)}
            />

            <ConfirmationDialog
                show={discardOpen}
                title={<FormattedMessage defaultMessage='Discard changes?'/>}
                message={<FormattedMessage defaultMessage='You have unsaved Routine changes. If you close now, those changes will be lost.'/>}
                confirmButtonText={<FormattedMessage defaultMessage='Discard'/>}
                isDestructive={true}
                onConfirm={confirmDiscard}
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

            {agentId && historyItem && (
                <RoutineHistoryModal
                    show={Boolean(historyItem)}
                    agentId={agentId}
                    routineId={historyItem.id}
                    routineTitle={historyItem.fields.title}
                    onClose={() => setHistoryItem(null)}
                />
            )}
        </Stack>
    );
};

export default RoutinesTab;
