// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import styled from 'styled-components';
import {FormattedMessage} from 'react-intl';
import {LightbulbOutlineIcon} from '@mattermost/compass-icons/components';
import {Dropdown} from '@mattermost/compass-ui/components/dropdown';
import {Icon} from '@mattermost/compass-ui/components/icon';

import {useBotlist} from '@/bots';
import {useIsLicensedFor} from '@/license';

import {BotDropdown} from './bot_selector';

const SearchHintsContainer = styled.div`
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: var(--spacing-xl) var(--spacing-xxl);
    border-radius: 4px;
`;

const HintContent = styled.div`
    display: flex;
    align-items: center;
`;

// The compass Icon strips the icon font's built-in clear space and its trailing margin, so space the
// glyph and the text after it to line up with the host's tip icon (a 1.2em box plus an 8px margin).
// Margin, not padding: the Icon has a fixed size, so padding would shrink the glyph instead.
const LightbulbIcon = styled(Icon)`
    margin: 0 var(--spacing-m) 0 var(--spacing-xxxs);
    color: var(--center-channel-color-56);
`;

const HintText = styled.span`
    color: rgba(var(--center-channel-text-rgb), 0.64);
    font-size: 14px;
`;

const SearchWithContainer = styled.div`
    display: flex;
    align-items: center;
    gap: 8px;
`;

const SearchWithLabel = styled.span`
    color: rgba(var(--center-channel-text-rgb), 0.64);
    font-size: 11px;
    font-weight: 600;
	line-height: 16px;
	letter-spacing: 0.22px;
	text-transform: uppercase;
`;

type AgentTriggerProps = Omit<React.ComponentProps<typeof Dropdown>, 'isOpen'> & {$isActive?: boolean};

// DotMenu hands its custom trigger an active flag and a key handler written for a div. The compass
// Dropdown is a real button, which already opens on Enter and Space, so the handler is dropped to
// keep those keys from toggling the menu twice.
// eslint-disable-next-line @typescript-eslint/no-unused-vars -- dropped on purpose, see above
const AgentTrigger = ({$isActive, onKeyDown, role, tabIndex, ...props}: AgentTriggerProps) => (
    <Dropdown
        {...props}
        size='small'
        isOpen={$isActive}
        aria-haspopup='menu'
        aria-expanded={$isActive}
    />
);

// BotDropdown takes its trigger as a styled component.
const SelectorTrigger = styled(AgentTrigger)``;

const SearchHints = () => {
    const {bots, activeBot, setActiveBot} = useBotlist();
    const currentBotName = activeBot?.displayName ?? '';
    const semanticSearchLicensed = useIsLicensedFor('semantic_search');

    if (!semanticSearchLicensed || !bots || bots.length === 0) {
        return null;
    }

    return (
        <SearchHintsContainer>
            <HintContent>
                <LightbulbIcon
                    glyph={<LightbulbOutlineIcon/>}
                    size='16'
                />
                <HintText>
                    <FormattedMessage defaultMessage='Agents searches only content you have access to'/>
                </HintText>
            </HintContent>
            <SearchWithContainer>
                <SearchWithLabel>
                    <FormattedMessage defaultMessage='SEARCH WITH'/>
                </SearchWithLabel>
                <BotDropdown
                    bots={bots}
                    activeBot={activeBot}
                    setActiveBot={setActiveBot}
                    container={SelectorTrigger}

                    // The host search box closes on clicks outside its DOM subtree but exempts clicks
                    // inside a .MuiModal-root. Rendering the menu inline instead gets it clipped by the box.
                    floatingClassName='MuiModal-root'
                >
                    {currentBotName}
                </BotDropdown>
            </SearchWithContainer>
        </SearchHintsContainer>
    );
};

export default SearchHints;
