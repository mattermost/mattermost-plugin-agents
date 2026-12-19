// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import styled from 'styled-components';

export const Stack = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-l);
`;

export const FormStack = styled.form`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xxl);
    max-width: 40rem;
`;

export const Header = styled.div`
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--spacing-m);
`;

export const Subtitle = styled.p`
    margin: 0;
    color: rgba(var(--center-channel-color-rgb), 0.75);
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

export const RowTitle = styled.div`
    font-weight: var(--font-weight-semibold);
`;

export const RowMeta = styled.div`
    color: rgba(var(--center-channel-color-rgb), 0.75);
    font-size: var(--font-size-75);
`;

export const RowActions = styled.div`
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--spacing-s);
`;

export const Actions = styled.div`
    display: flex;
    justify-content: flex-end;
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

export const DayChip = styled.button<{$active: boolean}>`
    min-width: var(--spacing-xxxxl);
    padding: var(--spacing-xs) var(--spacing-s);
    border: 1px solid ${({$active}) => ($active ? 'var(--button-bg)' : 'rgba(var(--center-channel-color-rgb), 0.16)')};
    border-radius: var(--radius-s);
    background: ${({$active}) => ($active ? 'rgba(var(--button-bg-rgb), 0.08)' : 'transparent')};
    color: var(--center-channel-color);
    cursor: pointer;
`;

export const Centered = styled.div`
    display: flex;
    justify-content: center;
    padding: var(--spacing-xxl);
`;

