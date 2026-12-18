// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useEffect, useMemo} from 'react';
import styled from 'styled-components';
import {FormattedMessage} from 'react-intl';
import {useSelector, useDispatch} from 'react-redux';

import {CogOutlineIcon} from '@mattermost/compass-icons/components';
import {MenuItem} from '@mattermost/compass-ui/components/menu-item';
import {PopoverMenuDivider} from '@mattermost/compass-ui/components/popover-menu';

import {menuIcon} from '@/components/menu/menu_parts';
import {getSkills, getPinnedSkillIds} from '@/selectors';
import {fetchSkills, fetchPinnedSkillIds, ShowSkillsModalHandler} from '@/redux';
import {renderSkill} from '@/client';
import {Skill} from '@/types';
import {LLMBot, useBotlist} from '@/bots';
import {DropdownBotSelector} from '@/components/bot_selector';

const EMPTY_BOTS: LLMBot[] = [];

function dismissMenu() {
    document.getElementById('backdropForMenuComponent')?.click();
}

// Legacy MUI submenus render with zero vertical list padding, whereas Compass PopoverMenu
// supplies its own surface padding; zero ours inside a Compass submenu to avoid doubling it.
const MenuContent = styled.div`
    padding: var(--spacing-s) 0;

    .menu_menuStyled--compass & {
        padding: 0;
    }
`;

const AgentSelectorWrapper = styled.div`
    padding: 0 4px;
    margin-bottom: 4px;
`;

interface Props {
    draft: any;
    getSelectedText: () => {start: number; end: number};
    updateText: (message: string) => void;
    channelId: string;
    isRHS: boolean;
}

const SkillsDropdown = ({updateText, channelId}: Props) => {
    const dispatch = useDispatch();
    const allSkills = useSelector(getSkills);
    const pinnedIds = useSelector(getPinnedSkillIds);

    // Pinned skills (set in Manage skills) come first.
    const skills = useMemo(() => {
        const pinned = new Set(pinnedIds);
        return [...allSkills.filter((s) => pinned.has(s.id)), ...allSkills.filter((s) => !pinned.has(s.id))];
    }, [allSkills, pinnedIds]);

    // Selection is backed by the shared selected-agent preference so the
    // "GENERATE WITH:" menu stays in sync with the RHS and all other surfaces.
    const {bots: botlist, activeBot, setActiveBot} = useBotlist();
    const bots = botlist ?? EMPTY_BOTS;
    const isBotDMChannel = bots.some((b: LLMBot) => b.dmChannelID === channelId);
    const selectedBot = activeBot;

    useEffect(() => {
        dispatch(fetchSkills() as any);
        dispatch(fetchPinnedSkillIds() as any);
    }, [dispatch]);

    const handleSkillClick = useCallback(async (skill: Skill) => {
        dismissMenu();
        try {
            const botUsername = selectedBot?.username;
            const result = await renderSkill(skill.id, channelId, selectedBot?.id);
            if (!isBotDMChannel && botUsername) {
                updateText(`@${botUsername} ${result.rendered}`);
            } else {
                updateText(result.rendered);
            }
        } catch (e) {
            console.error('Failed to render skill:', e); // eslint-disable-line no-console
        }
    }, [channelId, updateText, selectedBot, isBotDMChannel]);

    const handleCreateClick = useCallback(() => {
        dismissMenu();
        dispatch({type: ShowSkillsModalHandler, show: true});
    }, [dispatch]);

    const showBotSelector = !isBotDMChannel && bots.length > 0;

    return (
        <MenuContent>
            {showBotSelector && (
                <AgentSelectorWrapper>
                    <DropdownBotSelector
                        bots={bots}
                        activeBot={selectedBot}
                        setActiveBot={setActiveBot}
                    />
                </AgentSelectorWrapper>
            )}
            {skills.length > 0 ? (
                skills.map((skill) => (
                    <MenuItem
                        key={skill.id}
                        role='menuitem'
                        label={skill.name}
                        leadingElement={false}
                        onClick={() => handleSkillClick(skill)}
                    />
                ))
            ) : (
                <MenuItem
                    role='menuitem'
                    label={<FormattedMessage defaultMessage='No skills yet'/>}
                    leadingElement={false}
                    disabled={true}
                />
            )}
            <PopoverMenuDivider/>
            <MenuItem
                role='menuitem'
                label={<FormattedMessage defaultMessage='Manage skills'/>}
                leadingElement={true}
                leadingVisual={menuIcon(<CogOutlineIcon/>)}
                onClick={handleCreateClick}
            />
        </MenuContent>
    );
};

export default SkillsDropdown;
