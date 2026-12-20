// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useMemo} from 'react';
import {FormattedMessage, useIntl} from 'react-intl';
import {ClockOutlineIcon} from '@mattermost/compass-icons/components';

import {Combobox} from '@mattermost/compass-ui/components/combobox';
import {FieldMessage} from '@mattermost/compass-ui/components/field-message';
import {Icon} from '@mattermost/compass-ui/components/icon';
import {SegmentedControl} from '@mattermost/compass-ui/components/segmented-control';
import {Select} from '@mattermost/compass-ui/components/select';
import {TextArea} from '@mattermost/compass-ui/components/text-area';
import {TextInput} from '@mattermost/compass-ui/components/text-input';

import {getPortalTarget} from '@/utils/dom';

import {
    CustomRecurrence,
    DayChip,
    DaysRow,
    FieldLabel,
    FormStack,
    ScheduleRow,
    ScheduleTime,
    ScheduleTimezone,
    TimeField,
    TimeFieldControl,
    TimeFieldIcon,
    TimeFieldInput,
    TimeFieldMeridiem,
} from '@/components/agents/tabs/routines_tab_styles';
import {
    RECURRENCE_CUSTOM,
    RECURRENCE_DAILY,
    RECURRENCE_MONTHLY,
    RECURRENCE_ONCE,
    RECURRENCE_WEEKDAYS,
    RECURRENCE_WEEKLY,
    WEEKDAYS,
    applyMeridiem,
    applyRecurrencePreset,
    formatMonthWeekOrdinal,
    formatTimeFieldValue,
    getMeridiem,
    listTimezoneOptions,
    parseTimeFieldValue,
    todayMonthWeek,
    todayWeekdayBit,
    type FieldErrors,
    type FormFields,
    type Meridiem,
} from '@/components/agents/tabs/routines_tab_model';

export type RoutineScheduleFormProps = {
    form: FormFields;
    fieldErrors: FieldErrors;
    saving: boolean;
    useMilitaryTime: boolean;
    userTimezone: string;
    onChange: (fields: FormFields) => void;
    agentPicker?: React.ReactNode;
    notice?: React.ReactNode;
};

/**
 * Shared create/edit fields for agent-editor and product Routines surfaces.
 */
const RoutineScheduleForm = ({
    form,
    fieldErrors,
    saving,
    useMilitaryTime,
    userTimezone,
    onChange,
    agentPicker,
    notice,
}: RoutineScheduleFormProps) => {
    const intl = useIntl();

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

    const recurrenceOptions = useMemo(() => {
        const tz = form.timezone || userTimezone || 'UTC';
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
    }, [dayLabelsLong, form.timezone, intl, userTimezone]);

    const timezoneOptions = useMemo(
        () => listTimezoneOptions(form.timezone || userTimezone),
        [form.timezone, userTimezone],
    );

    const toggleDay = (bit: number) => {
        if (saving) {
            return;
        }
        const next = form.days_of_week & bit ? form.days_of_week & ~bit : form.days_of_week | bit;
        onChange({...form, days_of_week: next || bit});
    };

    return (
        <FormStack>
            {notice}
            {agentPicker}
            <TextInput
                label={intl.formatMessage({defaultMessage: 'Title'})}
                value={form.title}
                onChange={(e) => onChange({...form, title: e.target.value})}
                disabled={saving}
                message={fieldErrors.title}
                {...(fieldErrors.title ? {messageTone: 'error' as const} : {})}
            />
            <TextArea
                label={intl.formatMessage({defaultMessage: 'Instructions'})}
                value={form.prompt}
                onChange={(e) => onChange({...form, prompt: e.target.value})}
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
                                value={formatTimeFieldValue(form.time_of_day, useMilitaryTime)}
                                placeholder={useMilitaryTime ? 'HH:MM' : 'H:MM'}
                                disabled={saving}
                                onChange={(e) => {
                                    const next = parseTimeFieldValue(
                                        e.target.value,
                                        useMilitaryTime,
                                        getMeridiem(form.time_of_day),
                                    );
                                    if (next) {
                                        onChange({...form, time_of_day: next});
                                        return;
                                    }
                                    onChange({...form, time_of_day: e.target.value});
                                }}
                            />
                            {!useMilitaryTime && (
                                <TimeFieldMeridiem>
                                    <SegmentedControl
                                        role='radiogroup'
                                        size='small'
                                        aria-label={intl.formatMessage({defaultMessage: 'AM or PM'})}
                                        value={getMeridiem(form.time_of_day)}
                                        onChange={(key) => onChange({
                                            ...form,
                                            time_of_day: applyMeridiem(form.time_of_day, key as Meridiem),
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
                            value={form.timezone}
                            options={timezoneOptions}
                            onChange={(value) => {
                                if (typeof value === 'string' && value) {
                                    onChange({...form, timezone: value});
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
                value={form.recurrence || RECURRENCE_WEEKDAYS}
                options={recurrenceOptions}
                onChange={(value) => onChange(applyRecurrencePreset(form, value))}
                disabled={saving}
                portalContainer={getPortalTarget()}
                listboxLabel={intl.formatMessage({defaultMessage: 'Repeat'})}
            />
            {form.recurrence === RECURRENCE_CUSTOM && (
                <CustomRecurrence>
                    <div>
                        <FieldLabel><FormattedMessage defaultMessage='Days'/></FieldLabel>
                        <DaysRow
                            role='group'
                            aria-label={intl.formatMessage({defaultMessage: 'Days'})}
                        >
                            {WEEKDAYS.map((d) => {
                                const active = (form.days_of_week & d.bit) !== 0;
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
                        value={String(form.recurrence_interval || 1)}
                        onChange={(e) => {
                            const n = Number(e.target.value);
                            onChange({
                                ...form,
                                recurrence_interval: Number.isFinite(n) && n >= 1 ? Math.min(365, Math.floor(n)) : 1,
                            });
                        }}
                        disabled={saving}
                    />
                </CustomRecurrence>
            )}
        </FormStack>
    );
};

export default RoutineScheduleForm;
