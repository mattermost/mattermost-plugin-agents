// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import styled from 'styled-components';

import {Modal} from '@mattermost/compass-ui/components/modal';

/**
 * Create/edit Routine dialog: dirty Cancel/Save floats over the body so mounting
 * the footer does not grow modal height (Matt 2026-12-19).
 */
export const RoutineEditorModal = styled(Modal)`
    && {
        position: relative;
    }

    && [class*='modal-footer'] {
        position: absolute;
        inset-inline: 0;
        bottom: 0;
        z-index: 1;
        background-color: var(--center-channel-bg);
    }
`;

export const Stack = styled.div<{$fill?: boolean}>`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-l);
    width: 100%;
    ${({$fill}) => ($fill ? `
        flex: 1 1 0;
        height: 100%;
        min-height: 0;
    ` : '')}
`;

/** Grows inside a $fill Stack so Compass EmptyState can vertically center. */
export const EmptyFill = styled.div`
    display: flex;
    flex: 1 1 0;
    flex-direction: column;
    min-height: 0;
    width: 100%;
`;

export const FormStack = styled.div<{$footerPad?: boolean}>`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xxl);
    width: 100%;
    /* Clear the floating footer (padding-block + medium button ≈ spacing-xxxxl). */
    padding-bottom: ${({$footerPad}) => (
        $footerPad ? 'calc((var(--spacing-xxl) * 2) + var(--spacing-xxxxl))' : '0'
    )};
`;

export const Header = styled.div`
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--spacing-m);
`;

export const Subtitle = styled.p`
    margin: 0;
    color: var(--center-channel-color-muted, rgba(var(--center-channel-color-rgb), 0.75));
    font-size: var(--font-size-100);
`;

export const List = styled.ul`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-s);
    margin: 0;
    padding: 0;
    list-style: none;
`;

export const Row = styled.li`
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--spacing-m);
    padding: var(--spacing-m);
    border-block: 1px solid rgba(var(--center-channel-color-rgb), 0.08);
`;

export const RowMain = styled.div`
    min-width: 0;
`;

export const RowTitleLine = styled.div`
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: var(--spacing-s);
    min-width: 0;
`;

export const RowTitle = styled.div`
    font-weight: var(--font-weight-semibold);
    min-width: 0;
`;

/** Same size as RowTitle, regular weight — schedule summary beside the name. */
export const RowSchedule = styled.div`
    font-weight: var(--font-weight-regular, 400);
    color: var(--center-channel-color-muted, rgba(var(--center-channel-color-rgb), 0.75));
    min-width: 0;
`;

export const RowMeta = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xxs);
    margin-top: var(--spacing-xxs);
    color: var(--center-channel-color-muted, rgba(var(--center-channel-color-rgb), 0.75));
    font-size: var(--font-size-75);
`;

export const RowActions = styled.div`
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--spacing-s);
`;

export const FieldLabel = styled.div`
    font-size: var(--font-size-75);
    font-weight: var(--font-weight-semibold);
`;

/** Time + Timezone on one row; equal 50/50 columns. */
export const ScheduleRow = styled.div`
    display: flex;
    flex-wrap: wrap;
    align-items: stretch;
    gap: var(--spacing-m);
    width: 100%;
`;

export const ScheduleTime = styled.div`
    flex: 1 1 0;
    min-width: 0;
`;

export const ScheduleTimezone = styled.div`
    flex: 1 1 0;
    min-width: 0;
`;

/** Custom recurrence: Days group then interval field. */
export const CustomRecurrence = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xxl);
    width: 100%;
`;

export const DaysRow = styled.div`
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--spacing-xs);
    margin-top: var(--spacing-s);
`;

/**
 * Compact Mon–Sun multi-select toggles (tokenized to match Compass Button/SegmentedControl density).
 * Interim until compass-ui ships a day-toggle / multi-select chip pattern — do not grow into a parallel DS.
 */
export const DayChip = styled.button<{$active: boolean; $invalid?: boolean}>`
    box-sizing: border-box;
    display: inline-flex;
    flex-shrink: 0;
    align-items: center;
    justify-content: center;
    min-width: var(--spacing-xxxxl);
    min-height: calc(var(--spacing-l) + var(--spacing-xl));
    margin: 0;
    padding: var(--spacing-xxs) var(--spacing-s);
    border: 1px solid ${({$active, $invalid}) => {
        if ($invalid) {
            return 'var(--error-text)';
        }
        return $active ? 'var(--button-bg)' : 'rgba(var(--center-channel-color-rgb), var(--opacity-16))';
    }};
    border-radius: var(--radius-s);
    background: ${({$active}) => (
        $active ? 'rgba(var(--button-bg-rgb), var(--opacity-8))' : 'var(--center-channel-bg)'
    )};
    color: ${({$active}) => (
        $active ? 'var(--button-bg)' : 'var(--center-channel-color)'
    )};
    font-family: var(--font-family-body);
    font-size: var(--font-size-75);
    font-weight: var(--font-weight-semibold);
    line-height: var(--line-height-75);
    cursor: pointer;

    &:hover:not(:disabled) {
        background: ${({$active}) => (
        $active ? 'rgba(var(--button-bg-rgb), var(--opacity-12))' : 'rgba(var(--center-channel-color-rgb), var(--opacity-4))'
    )};
    }

    &:focus-visible {
        outline: 2px solid var(--focus-ring-color);
        outline-offset: 2px;
    }

    &:disabled {
        opacity: var(--opacity-56);
        cursor: not-allowed;
    }
`;

/** Single bordered control: leading clock + time value, optional AM/PM. */
export const TimeField = styled.div`
    margin-top: var(--spacing-s);
    width: 100%;
`;

export const TimeFieldControl = styled.div<{$invalid?: boolean; $disabled?: boolean; $withMeridiem?: boolean}>`
    display: flex;
    align-items: center;
    gap: var(--spacing-xs);
    width: 100%;
    /* Match Compass medium TextInput control height. */
    height: 40px;
    min-height: 40px;
    box-sizing: border-box;
    /*
     * Without AM/PM: match medium TextInput padding.
     * With AM/PM: drop block/end padding so TimeFieldMeridiem can inset the
     * SegmentedControl equally from the top, right, and bottom edges.
     */
    padding-block: ${({$withMeridiem}) => ($withMeridiem ? 0 : 'var(--spacing-s)')};
    padding-inline-start: var(--spacing-l);
    padding-inline-end: ${({$withMeridiem}) => ($withMeridiem ? 0 : 'var(--spacing-l)')};
    border-radius: var(--radius-s);
    background-color: var(--center-channel-bg);
    box-shadow: inset 0 0 0 1px ${({$invalid}) => (
        $invalid ? 'var(--error-text)' : 'rgba(var(--center-channel-color-rgb), 0.16)'
    )};
    opacity: ${({$disabled}) => ($disabled ? 0.56 : 1)};
    cursor: ${({$disabled}) => ($disabled ? 'not-allowed' : 'text')};

    &:focus-within {
        box-shadow:
            inset 0 0 0 1px var(--focus-ring-color),
            0 0 0 1px var(--focus-ring-color);
    }
`;

export const TimeFieldInput = styled.input`
    flex: 1 1 auto;
    min-width: 0;
    min-height: 100%;
    margin: 0;
    padding: 0;
    border: 0;
    background: transparent;
    font-family: var(--font-family-body);
    /* Match Compass medium TextInput typography (not small). */
    font-size: var(--font-size-100);
    line-height: var(--line-height-100);
    font-weight: var(--font-weight-regular);
    color: var(--center-channel-color);

    &:focus {
        outline: none;
    }

    &::placeholder {
        color: rgba(var(--center-channel-color-rgb), 0.64);
    }

    &:disabled {
        cursor: not-allowed;
    }
`;

export const TimeFieldIcon = styled.span`
    display: inline-flex;
    flex-shrink: 0;
    align-items: center;
    color: rgba(var(--center-channel-color-rgb), 0.64);
`;

/** Equal inset around nested AM/PM from the control’s top, right, and bottom. */
export const TimeFieldMeridiem = styled.div`
    display: flex;
    flex-shrink: 0;
    align-items: center;
    align-self: stretch;
    box-sizing: border-box;
    padding-block: var(--spacing-xxxs);
    padding-inline-end: var(--spacing-xxxs);
`;

export const Centered = styled.div`
    display: flex;
    justify-content: center;
    padding: var(--spacing-xxl);
`;

export const FormHeader = styled.div`
    display: flex;
    align-items: center;
    gap: var(--spacing-s);
`;

export const FormTitle = styled.h3`
    margin: 0;
    font-size: var(--font-size-200);
    font-weight: var(--font-weight-semibold);
`;
