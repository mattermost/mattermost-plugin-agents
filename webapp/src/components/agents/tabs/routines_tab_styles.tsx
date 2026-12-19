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

export const DaysRow = styled.div`
    display: flex;
    flex-wrap: wrap;
    gap: var(--spacing-xs);
    margin-top: var(--spacing-s);
`;

/** Native time input + optional AM/PM segment on one row. */
export const TimeRow = styled.div`
    display: flex;
    align-items: flex-start;
    gap: var(--spacing-s);
    margin-top: var(--spacing-s);
    width: 100%;
`;

export const TimeInputGrow = styled.div`
    flex: 1 1 auto;
    min-width: 0;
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
