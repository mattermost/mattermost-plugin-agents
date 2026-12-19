// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import styled from 'styled-components';
import {FormattedMessage, useIntl} from 'react-intl';

import {EmptyState} from '@mattermost/compass-ui/components/empty-state';

/**
 * Product sidebar Routines shell (PR1). User-owned CRUD lands in PR2; admin
 * Routines stay on the agent editor tab.
 */
const RoutinesPage = () => {
    const intl = useIntl();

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
                <PageBody>
                    <EmptyState
                        title={intl.formatMessage({defaultMessage: 'No Routines yet'})}
                        description={intl.formatMessage({defaultMessage: 'Your Routines will appear here. Agent managers can create admin Routines on each agent’s Routines tab.'})}
                    />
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

const PageBody = styled.div`
    display: flex;
    flex: 1 1 0;
    flex-direction: column;
    min-height: 0;
    padding-bottom: var(--spacing-xxl);
`;

export default RoutinesPage;
