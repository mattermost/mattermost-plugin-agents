// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {useIntl} from 'react-intl';

import {EmptyState} from '@mattermost/compass-ui/components/empty-state';

import {EmptyFill, Stack} from '@/components/agents/tabs/routines_tab_styles';

/**
 * Personal (user-owned) Routines. API CRUD for this surface ships with PR2;
 * until then show a clear empty state — not agent-owned rows.
 */
const MyRoutinesPanel = () => {
    const intl = useIntl();

    return (
        <Stack $fill={true}>
            <EmptyFill>
                <EmptyState
                    title={intl.formatMessage({defaultMessage: 'No personal Routines yet'})}
                    description={intl.formatMessage({defaultMessage: 'Personal Routines you own will appear here. Agent schedules live on the Agent routines tab (and each agent’s Routines editor).'})}
                    titleLevel={3}
                />
            </EmptyFill>
        </Stack>
    );
};

export default MyRoutinesPanel;
