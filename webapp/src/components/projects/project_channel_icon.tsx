// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import styled from 'styled-components';

import {FlagOutlineIcon, LockOutlineIcon} from '@mattermost/compass-icons/components';

// The Public and Private Project tiles in the new channel dialog: a round icon the size of the
// dialog's own Public and Private Channel icons, with a lock on the private one.
const ProjectChannelIcon = ({locked}: {locked: boolean}) => (
    <Tile
        aria-hidden={true}
        data-testid={locked ? 'project-private-tile-icon' : 'project-public-tile-icon'}
    >
        <FlagOutlineIcon size={24}/>
        {locked && (
            <Lock>
                <LockOutlineIcon size={12}/>
            </Lock>
        )}
    </Tile>
);

export default ProjectChannelIcon;

const Tile = styled.span`
    position: relative;
    display: inline-flex;
    width: 40px;
    height: 40px;
    flex: none;
    align-items: center;
    justify-content: center;
    border-radius: 50%;
    background: rgba(var(--center-channel-color-rgb), 0.08);
    color: rgba(var(--center-channel-color-rgb), 0.64);

    .public-private-selector-button.selected & {
        background: rgba(var(--button-bg-rgb), 0.12);
        color: var(--button-bg);
    }
`;

const Lock = styled.span`
    position: absolute;
    right: -2px;
    bottom: -2px;
    display: inline-flex;
    width: 18px;
    height: 18px;
    align-items: center;
    justify-content: center;
    border: 2px solid var(--center-channel-bg);
    border-radius: 50%;
    background: var(--center-channel-bg);
`;
