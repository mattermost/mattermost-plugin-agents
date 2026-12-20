// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useEffect, useState} from 'react';
import styled from 'styled-components';
import {FormattedMessage, useIntl} from 'react-intl';
import {CalendarOutlineIcon} from '@mattermost/compass-icons/components';

import {Button} from '@mattermost/compass-ui/components/button';
import {Icon} from '@mattermost/compass-ui/components/icon';
import {Spinner} from '@mattermost/compass-ui/components/spinner';
import {Tabs} from '@mattermost/compass-ui/components/tabs';

import {useRoutinesFeature} from '@/hooks/use_routines_feature';

import AgentRoutinesPanel, {type AgentRoutinesCreateControls} from './agent_routines_panel';
import MyRoutinesPanel from './my_routines_panel';

export type RoutinesTabKey = 'agent' | 'my';

/** Session-scoped last Routines page tab (survives LHS leave/return). */
export const ROUTINES_TAB_STORAGE_KEY = 'mattermost-ai-routines-active-tab';

export const readStoredRoutinesTab = (): RoutinesTabKey | null => {
    try {
        const value = sessionStorage.getItem(ROUTINES_TAB_STORAGE_KEY);
        if (value === 'agent' || value === 'my') {
            return value;
        }
    } catch {
        // Private mode / blocked storage — treat as first visit.
    }
    return null;
};

export const writeStoredRoutinesTab = (tab: RoutinesTabKey) => {
    try {
        sessionStorage.setItem(ROUTINES_TAB_STORAGE_KEY, tab);
    } catch {
        // Ignore persistence failures.
    }
};

export const resolveRoutinesTab = (
    agentTabVisible: boolean,
    preferred: RoutinesTabKey | null,
): RoutinesTabKey => {
    if (preferred === 'agent' && agentTabVisible) {
        return 'agent';
    }
    if (preferred === 'my') {
        return 'my';
    }

    // First visit: first available tab.
    return agentTabVisible ? 'agent' : 'my';
};

/**
 * Product sidebar Routines view. LHS only navigates here; CRUD lives on the
 * active tab (Agent routines for managers, My routines for everyone).
 */
const RoutinesPage = () => {
    const intl = useIntl();
    const {loading, agentTabVisible} = useRoutinesFeature();
    const [activeTab, setActiveTab] = useState<RoutinesTabKey | null>(null);
    const [createControls, setCreateControls] = useState<AgentRoutinesCreateControls | null>(null);

    useEffect(() => {
        if (loading) {
            return;
        }
        setActiveTab((prev) => {
            if (prev === 'agent' && !agentTabVisible) {
                writeStoredRoutinesTab('my');
                return 'my';
            }
            if (prev !== null) {
                return prev;
            }
            return resolveRoutinesTab(agentTabVisible, readStoredRoutinesTab());
        });
    }, [loading, agentTabVisible]);

    const selectTab = (key: RoutinesTabKey) => {
        setActiveTab(key);
        writeStoredRoutinesTab(key);
        if (key !== 'agent') {
            setCreateControls(null);
        }
    };

    const onCreateControlsChange = useCallback((controls: AgentRoutinesCreateControls | null) => {
        setCreateControls(controls);
    }, []);

    const tabs = [
        ...(agentTabVisible ? [{
            key: 'agent' as const,
            label: <FormattedMessage defaultMessage='Agent routines'/>,
        }] : []),
        {
            key: 'my' as const,
            label: <FormattedMessage defaultMessage='My routines'/>,
        },
    ];

    const showHeaderAdd = activeTab === 'agent' && agentTabVisible;

    let body = (
        <Centered>
            <Spinner size='20'/>
        </Centered>
    );
    if (!loading && activeTab !== null) {
        body = activeTab === 'agent' && agentTabVisible ? (
            <AgentRoutinesPanel onCreateControlsChange={onCreateControlsChange}/>
        ) : (
            <MyRoutinesPanel/>
        );
    }

    return (
        <PageContainer>
            <ContentColumn>
                <PageHeader>
                    <TitleBlock>
                        <PageTitle>
                            <FormattedMessage defaultMessage='Routines'/>
                        </PageTitle>
                        <Subtitle>
                            <FormattedMessage defaultMessage='Run an agent on a schedule.'/>
                        </Subtitle>
                    </TitleBlock>
                    {showHeaderAdd && (
                        <HeaderActions>
                            <Button
                                emphasis='primary'
                                leadingIcon={<Icon glyph={<CalendarOutlineIcon/>}/>}
                                onClick={() => createControls?.openCreate()}
                                disabled={!createControls || createControls.disabled}
                            >
                                <FormattedMessage defaultMessage='Add agent routine'/>
                            </Button>
                        </HeaderActions>
                    )}
                </PageHeader>
                {tabs.length > 1 && activeTab && (
                    <TabBar
                        tabs={tabs}
                        activeKey={activeTab}
                        onChange={(key) => selectTab(key as RoutinesTabKey)}
                        aria-label={intl.formatMessage({defaultMessage: 'Routine lists'})}
                    />
                )}
                <PageBody>
                    {body}
                </PageBody>
            </ContentColumn>
        </PageContainer>
    );
};

const CONTENT_MAX_WIDTH = '960px';

const PageContainer = styled.div`
    display: flex;
    flex: 1 1 0;
    flex-direction: column;
    min-height: 0;
    width: 100%;
`;

const ContentColumn = styled.div`
    display: flex;
    flex: 1 1 0;
    flex-direction: column;
    min-height: 0;
    width: 100%;
    max-width: ${CONTENT_MAX_WIDTH};
    margin: 0 auto;
    padding: 0 var(--spacing-xxxl);
`;

// Match Skills / All agents page chrome (title size, header padding, subtitle).
const PageHeader = styled.div`
    display: flex;
    flex: 0 0 auto;
    align-items: center;
    justify-content: space-between;
    gap: var(--spacing-l);
    min-width: 0;
    padding: var(--spacing-xxxxxl) 0 var(--spacing-xxl);
`;

const TitleBlock = styled.div`
    display: flex;
    flex: 1;
    flex-direction: column;
    align-items: flex-start;
    gap: var(--spacing-xxxs);
    min-width: 0;
`;

const HeaderActions = styled.div`
    display: flex;
    flex-shrink: 0;
    align-items: center;
    gap: var(--spacing-xs);
`;

const PageTitle = styled.h1`
    margin: 0;
    max-width: 100%;
    overflow: hidden;
    font-family: var(--font-family-heading, 'Metropolis', sans-serif);
    font-size: var(--font-size-500);
    font-weight: var(--font-weight-semibold);
    line-height: var(--line-height-500);
    color: var(--center-channel-color);
    text-overflow: ellipsis;
    white-space: nowrap;
`;

const Subtitle = styled.p`
    margin: 0;
    font-family: var(--font-family-body, 'Open Sans', sans-serif);
    font-size: var(--font-size-75);
    font-weight: var(--font-weight-regular);
    line-height: var(--line-height-75);
    color: rgba(var(--center-channel-color-rgb), 0.75);
`;

const TabBar = styled(Tabs)`
    flex-shrink: 0;
    margin-bottom: var(--spacing-l);
`;

const PageBody = styled.div`
    display: flex;
    flex: 1 1 0;
    flex-direction: column;
    min-height: 0;
`;

const Centered = styled.div`
    display: flex;
    justify-content: center;
    padding: var(--spacing-xxl);
`;

export default RoutinesPage;
