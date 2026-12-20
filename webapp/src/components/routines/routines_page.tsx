// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useEffect, useState} from 'react';
import styled from 'styled-components';
import {FormattedMessage, useIntl} from 'react-intl';

import {Tabs} from '@mattermost/compass-ui/components/tabs';

import {useRoutinesFeature} from '@/hooks/use_routines_feature';

import AgentRoutinesPanel from './agent_routines_panel';
import MyRoutinesPanel from './my_routines_panel';

type RoutinesTabKey = 'agent' | 'my';

/**
 * Product sidebar Routines view. LHS only navigates here; CRUD lives on the
 * active tab (Agent routines for managers, My routines for everyone).
 */
const RoutinesPage = () => {
    const intl = useIntl();
    const {agentTabVisible} = useRoutinesFeature();
    const [activeTab, setActiveTab] = useState<RoutinesTabKey>(agentTabVisible ? 'agent' : 'my');

    useEffect(() => {
        if (!agentTabVisible && activeTab === 'agent') {
            setActiveTab('my');
        }
    }, [agentTabVisible, activeTab]);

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
                </PageHeader>
                {tabs.length > 1 && (
                    <TabBar
                        tabs={tabs}
                        activeKey={activeTab}
                        onChange={(key) => setActiveTab(key as RoutinesTabKey)}
                        aria-label={intl.formatMessage({defaultMessage: 'Routine lists'})}
                    />
                )}
                <PageBody>
                    {activeTab === 'agent' && agentTabVisible ? (
                        <AgentRoutinesPanel/>
                    ) : (
                        <MyRoutinesPanel/>
                    )}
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

const PageHeader = styled.div`
    display: flex;
    flex: 0 0 auto;
    align-items: flex-start;
    justify-content: space-between;
    gap: var(--spacing-l);
    padding: var(--spacing-xxl) 0 var(--spacing-l);
`;

const TitleBlock = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xs);
    min-width: 0;
`;

const PageTitle = styled.h1`
    margin: 0;
    font-family: var(--font-family-heading);
    font-size: var(--font-size-600);
    font-weight: var(--font-weight-semibold);
    line-height: var(--line-height-600);
`;

const Subtitle = styled.p`
    margin: 0;
    color: var(--center-channel-color-muted, rgba(var(--center-channel-color-rgb), 0.75));
    font-size: var(--font-size-100);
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
    padding-bottom: var(--spacing-xxl);
`;

export default RoutinesPage;
