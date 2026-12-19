// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import styled from 'styled-components';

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

export const FormStack = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xxl);
    width: 100%;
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
    border: 1px solid rgba(var(--center-channel-color-rgb), 0.08);
    border-radius: var(--radius-s);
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

/** Time + Timezone on one row; wraps on narrow widths. */
export const ScheduleRow = styled.div`
    display: flex;
    flex-wrap: wrap;
    align-items: flex-start;
    gap: var(--spacing-m);
    width: 100%;
`;

export const ScheduleTime = styled.div`
    flex: 1 1 0;
    min-width: calc(var(--spacing-xxxxl) * 5);
    max-width: calc(var(--spacing-xxxxl) * 8);
`;

export const ScheduleTimezone = styled.div`
    flex: 2 1 0;
    min-width: calc(var(--spacing-xxxxl) * 5);
`;

export const DaysRow = styled.div`
    display: flex;
    flex-wrap: wrap;
    gap: var(--spacing-xs);
    margin-top: var(--spacing-s);
`;

/** Single bordered control: leading clock + time value, optional divider + AM/PM. */
export const TimeField = styled.div`
    margin-top: var(--spacing-s);
    width: 100%;
`;

export const TimeFieldControl = styled.div<{$invalid?: boolean; $disabled?: boolean}>`
    display: flex;
    align-items: center;
    gap: var(--spacing-xs);
    width: 100%;
    min-height: 40px;
    box-sizing: border-box;
    /* Match Compass medium TextInput control padding. */
    padding: var(--spacing-s) var(--spacing-l);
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

export const TimeFieldDivider = styled.span`
    flex-shrink: 0;
    align-self: stretch;
    width: 1px;
    margin-block: var(--spacing-xs);
    background: rgba(var(--center-channel-color-rgb), 0.16);
`;

export const TimeFieldMeridiem = styled.div`
    flex-shrink: 0;
`;

export const DayChip = styled.button<{$active: boolean}>`
    min-width: var(--spacing-xxxxl);
    padding: var(--spacing-xs) var(--spacing-s);
    border: 1px solid ${({$active}) => ($active ? 'var(--button-bg)' : 'rgba(var(--center-channel-color-rgb), 0.16)')};
    border-radius: var(--radius-s);
    background: ${({$active}) => ($active ? 'rgba(var(--button-bg-rgb), 0.08)' : 'transparent')};
    color: var(--center-channel-color);
    cursor: pointer;

    &:focus-visible {
        outline: 2px solid var(--button-bg);
        outline-offset: 2px;
    }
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
