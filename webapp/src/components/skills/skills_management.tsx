// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback} from 'react';
import styled from 'styled-components';
import {useIntl} from 'react-intl';
import {useSelector, useDispatch} from 'react-redux';

import {Modal} from '@mattermost/compass-ui/components/modal';

import {getShowSkillsModal} from '@/selectors';
import {ShowSkillsModalHandler} from '@/redux';

import {AnimatedModalShell} from '@/components/animated_modal_shell';

import SkillsContent from './skills_content';

const Sheet = styled.div`
    display: flex;
    max-width: calc(100vw - 32px);
`;

const SkillsModalFrame = styled(Modal)`
    && {
        height: 80vh;
        max-width: 100%;
    }
`;

// Registered as a global component, which the host renders on every page but popout windows, and
// as a root component, which popouts get: the root copy renders only in a popout, so each window
// has one modal.
const isPopoutWindow = () => window.WebappUtils?.popouts?.isPopoutWindow?.() ?? window.location.pathname.includes('/_popout/');

export const PopoutSkillsManagement = () => (isPopoutWindow() ? <SkillsModal/> : null);

const SkillsModal = () => {
    const intl = useIntl();
    const dispatch = useDispatch();
    const show = useSelector(getShowSkillsModal);

    const handleClose = useCallback(() => {
        dispatch({type: ShowSkillsModalHandler, show: false});
    }, [dispatch]);

    const handleModalClick = (e: React.MouseEvent) => {
        e.stopPropagation();
    };

    return (
        <SkillsContent active={show}>
            {({title, showBack, onBack, body}) => (
                <AnimatedModalShell
                    show={show}
                    onBackdropClick={handleClose}
                    zIndex={2000}
                >
                    {/* eslint-disable-next-line agents/click-events-have-key-events, agents/no-static-element-interactions -- only stops clicks inside the sheet from reaching the backdrop */}
                    <Sheet
                        onClick={handleModalClick}
                    >
                        <SkillsModalFrame
                            open={show}
                            closeOnEscape={false}
                            size='medium'
                            title={title}
                            onClose={handleClose}
                            closeLabel={intl.formatMessage({defaultMessage: 'Close'})}
                            showBackButton={showBack}
                            onBack={onBack}
                            backLabel={intl.formatMessage({defaultMessage: 'Back to skills'})}
                            headerDivider={false}
                            bodyPadding='none'
                            scrollable={false}
                        >
                            {body}
                        </SkillsModalFrame>
                    </Sheet>
                </AnimatedModalShell>
            )}
        </SkillsContent>
    );
};

export default SkillsModal;
