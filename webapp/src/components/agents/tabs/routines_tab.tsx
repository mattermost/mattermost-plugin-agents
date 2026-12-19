// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useEffect, useRef, useState} from 'react';
import {FormattedMessage, useIntl} from 'react-intl';
import {useSelector} from 'react-redux';

import {Button} from '@mattermost/compass-ui/components/button';
import {Checkbox} from '@mattermost/compass-ui/components/checkbox';
import {EmptyState} from '@mattermost/compass-ui/components/empty-state';
import {SectionNotice} from '@mattermost/compass-ui/components/section-notice';
import {Spinner} from '@mattermost/compass-ui/components/spinner';
import {TextArea} from '@mattermost/compass-ui/components/text-area';
import {TextInput} from '@mattermost/compass-ui/components/text-input';
import {GlobalState} from '@mattermost/types/store';

import {
    createAgentRoutine,
    deleteAgentRoutine,
    getPluginConfig,
    listAgentRoutines,
    setAgentRoutineEnabled,
    updateAgentRoutine,
} from '@/client';
import ConfirmationDialog from '@/components/confirmation_dialog';
import {ToggleSwitch} from '@/components/toggle_switch';
import {useIsLicensedFor} from '@/license';
import {Routine, RoutineInput} from '@/types';

import {
    Actions,
    Centered,
    DayChip,
    DaysRow,
    FieldLabel,
    FormStack,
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

type Props = {
    agentId: string | undefined;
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

const emptyForm = (deliveryUserId: string, timezone: string): RoutineInput & {enabled: boolean} => ({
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

const RoutinesTab = ({agentId}: Props) => {
    const intl = useIntl();
    const routinesLicensed = useIsLicensedFor('routines');
    const currentUserId = useSelector((state: GlobalState) => state.entities.users.currentUserId);
    const userTimezone = useSelector((state: GlobalState) => {
        const user = state.entities.users.profiles[state.entities.users.currentUserId];
        return user?.timezone?.useAutomaticTimezone === 'true' ?
            (user.timezone?.automaticTimezone || 'UTC') :
            (user?.timezone?.manualTimezone || 'UTC');
    });

    const [systemEnabled, setSystemEnabled] = useState(false);
    const [routines, setRoutines] = useState<Routine[]>([]);
    const [loading, setLoading] = useState(true);
    const [error, setError] = useState<string | null>(null);
    const [editing, setEditing] = useState<Routine | null>(null);
    const [creating, setCreating] = useState(false);
    const [form, setForm] = useState(() => emptyForm(currentUserId, userTimezone));
    const [saving, setSaving] = useState(false);
    const [pendingDelete, setPendingDelete] = useState<Routine | null>(null);
    const mountedRef = useRef(true);

    const reload = async () => {
        if (!agentId) {
            setLoading(false);
            return;
        }
        setLoading(true);
        setError(null);
        try {
            const [cfg, list] = await Promise.all([getPluginConfig(), listAgentRoutines(agentId)]);
            if (!mountedRef.current) {
                return;
            }
            setSystemEnabled(Boolean(cfg.enableRoutines));
            setRoutines(list ?? []);
        } catch (e) {
            if (mountedRef.current) {
                setError(e instanceof Error ? e.message : intl.formatMessage({defaultMessage: 'Failed to load Routines'}));
            }
        } finally {
            if (mountedRef.current) {
                setLoading(false);
            }
        }
    };

    useEffect(() => {
        mountedRef.current = true;
        reload();
        return () => {
            mountedRef.current = false;
        };
    }, [agentId]); // eslint-disable-line react-hooks/exhaustive-deps -- reload on agent change

    if (!routinesLicensed) {
        return (
            <SectionNotice
                type='info'
                title={<FormattedMessage defaultMessage='Routines require an Enterprise license.'/>}
            />
        );
    }

    if (!agentId) {
        return (
            <SectionNotice
                type='info'
                title={<FormattedMessage defaultMessage='Save the agent first to add Routines.'/>}
            />
        );
    }

    if (error && !systemEnabled && !loading) {
        return (
            <SectionNotice
                type='danger'
                title={error}
            />
        );
    }

    if (!systemEnabled && !loading) {
        return (
            <SectionNotice
                type='info'
                title={<FormattedMessage defaultMessage='Routines are turned off'/>}
                description={<FormattedMessage defaultMessage='Enable Routines in Agents settings to create and run scheduled agent tasks. Stored Routines are kept while the setting is off.'/>}
            />
        );
    }

    const openCreate = () => {
        setEditing(null);
        setCreating(true);
        setForm(emptyForm(currentUserId, userTimezone));
    };

    const openEdit = (r: Routine) => {
        setCreating(false);
        setEditing(r);
        setForm({
            title: r.title,
            prompt: r.prompt,
            days_of_week: r.days_of_week,
            time_of_day: r.time_of_day,
            timezone: r.timezone,
            is_recurring: r.is_recurring,
            enabled: r.enabled,
            delivery_mode: r.delivery_mode || 'dm',
            delivery_user_id: r.delivery_user_id || currentUserId,
            skill_ids: r.skill_ids ?? [],
            updated_at: r.update_at,
        });
    };

    const closeForm = () => {
        setCreating(false);
        setEditing(null);
    };

    const toggleDay = (bit: number) => {
        setForm((prev) => {
            const next = prev.days_of_week & bit ? prev.days_of_week & ~bit : prev.days_of_week | bit;
            return {...prev, days_of_week: next || bit};
        });
    };

    const saveForm = async () => {
        setSaving(true);
        setError(null);
        try {
            if (editing) {
                await updateAgentRoutine(agentId, editing.id, form);
            } else {
                await createAgentRoutine(agentId, form);
            }
            closeForm();
            await reload();
        } catch (e) {
            setError(e instanceof Error ? e.message : intl.formatMessage({defaultMessage: 'Failed to save Routine'}));
        } finally {
            setSaving(false);
        }
    };

    const onToggleEnabled = async (r: Routine, enabled: boolean) => {
        setError(null);
        try {
            await setAgentRoutineEnabled(agentId, r.id, enabled);
            await reload();
        } catch (e) {
            setError(e instanceof Error ? e.message : intl.formatMessage({defaultMessage: 'Failed to update Routine'}));
        }
    };

    const confirmDelete = async () => {
        if (!pendingDelete || !agentId) {
            return;
        }
        const r = pendingDelete;
        setPendingDelete(null);
        setError(null);
        try {
            await deleteAgentRoutine(agentId, r.id);
            if (editing?.id === r.id) {
                closeForm();
            }
            await reload();
        } catch (e) {
            setError(e instanceof Error ? e.message : intl.formatMessage({defaultMessage: 'Failed to delete Routine'}));
        }
    };

    if (loading) {
        return (
            <Centered>
                <Spinner size='20'/>
            </Centered>
        );
    }

    if (creating || editing) {
        const dayLabels: Record<string, string> = {
            mon: intl.formatMessage({defaultMessage: 'Mon'}),
            tue: intl.formatMessage({defaultMessage: 'Tue'}),
            wed: intl.formatMessage({defaultMessage: 'Wed'}),
            thu: intl.formatMessage({defaultMessage: 'Thu'}),
            fri: intl.formatMessage({defaultMessage: 'Fri'}),
            sat: intl.formatMessage({defaultMessage: 'Sat'}),
            sun: intl.formatMessage({defaultMessage: 'Sun'}),
        };
        return (
            <FormStack
                onSubmit={(e) => {
                    e.preventDefault();
                    saveForm();
                }}
            >
                {error && (
                    <SectionNotice
                        type='danger'
                        title={error}
                    />
                )}
                <TextInput
                    label={intl.formatMessage({defaultMessage: 'Title'})}
                    value={form.title}
                    onChange={(e) => setForm({...form, title: e.target.value})}
                    required={true}
                />
                <TextArea
                    label={intl.formatMessage({defaultMessage: 'Instructions'})}
                    value={form.prompt}
                    onChange={(e) => setForm({...form, prompt: e.target.value})}
                    rows={6}
                    required={true}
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
                </div>
                <TextInput
                    label={intl.formatMessage({defaultMessage: 'Time (HH:MM)'})}
                    value={form.time_of_day}
                    onChange={(e) => setForm({...form, time_of_day: e.target.value})}
                    required={true}
                />
                <TextInput
                    label={intl.formatMessage({defaultMessage: 'Timezone'})}
                    value={form.timezone}
                    onChange={(e) => setForm({...form, timezone: e.target.value})}
                    required={true}
                />
                <Checkbox
                    id='routine-recurring'
                    checked={form.is_recurring}
                    onChange={(e) => setForm({...form, is_recurring: e.target.checked})}
                >
                    <FormattedMessage defaultMessage='Recurring'/>
                </Checkbox>
                {!editing && (
                    <Checkbox
                        id='routine-enabled'
                        checked={Boolean(form.enabled)}
                        onChange={(e) => setForm({...form, enabled: e.target.checked})}
                    >
                        <FormattedMessage defaultMessage='Enabled'/>
                    </Checkbox>
                )}
                <Actions>
                    <Button
                        type='button'
                        emphasis='tertiary'
                        size='small'
                        onClick={closeForm}
                        disabled={saving}
                    >
                        <FormattedMessage defaultMessage='Cancel'/>
                    </Button>
                    <Button
                        type='submit'
                        emphasis='primary'
                        size='small'
                        loading={saving}
                    >
                        <FormattedMessage defaultMessage='Save'/>
                    </Button>
                </Actions>
            </FormStack>
        );
    }

    return (
        <Stack>
            {error && (
                <SectionNotice
                    type='danger'
                    title={error}
                />
            )}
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
            {routines.length === 0 ? (
                <EmptyState
                    title={intl.formatMessage({defaultMessage: 'No Routines yet'})}
                    description={intl.formatMessage({defaultMessage: 'Create a Routine to run this agent on a schedule and deliver the result in a DM.'})}
                />
            ) : (
                <List>
                    {routines.map((r) => (
                        <Row key={r.id}>
                            <RowMain>
                                <RowTitle>{r.title}</RowTitle>
                                <RowMeta>
                                    <FormattedMessage
                                        defaultMessage='{time} · {tz} · next {next}'
                                        values={{
                                            time: r.time_of_day,
                                            tz: r.timezone,
                                            next: r.next_run_at ? new Date(r.next_run_at).toLocaleString() : '—',
                                        }}
                                    />
                                </RowMeta>
                            </RowMain>
                            <RowActions>
                                <ToggleSwitch
                                    checked={r.enabled}
                                    onChange={(to) => onToggleEnabled(r, to)}
                                    ariaLabel={intl.formatMessage({defaultMessage: 'Enabled'})}
                                    size='small'
                                />
                                <Button
                                    emphasis='tertiary'
                                    size='small'
                                    onClick={() => openEdit(r)}
                                >
                                    <FormattedMessage defaultMessage='Edit'/>
                                </Button>
                                <Button
                                    emphasis='tertiary'
                                    size='small'
                                    onClick={() => setPendingDelete(r)}
                                >
                                    <FormattedMessage defaultMessage='Delete'/>
                                </Button>
                            </RowActions>
                        </Row>
                    ))}
                </List>
            )}
            {pendingDelete && (
                <ConfirmationDialog
                    title={<FormattedMessage defaultMessage='Delete Routine'/>}
                    message={<FormattedMessage defaultMessage='Delete this Routine? This cannot be undone.'/>}
                    confirmButtonText={<FormattedMessage defaultMessage='Delete'/>}
                    isDestructive={true}
                    onConfirm={confirmDelete}
                    onCancel={() => setPendingDelete(null)}
                />
            )}
        </Stack>
    );
};

export default RoutinesTab;
