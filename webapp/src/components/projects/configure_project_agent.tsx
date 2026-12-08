// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useEffect, useRef, useState} from 'react';
import {FormattedMessage, useIntl} from 'react-intl';
import {useDispatch} from 'react-redux';

import {Button} from '@mattermost/compass-ui/components/button';
import {ErrorMessage} from '@mattermost/compass-ui/components/error-message';

import {getAgent, getProject, getServices} from '@/client';
import AgentSettingsModal from '@/components/agents/agent_settings_modal';
import type {ServiceInfo, UserAgent} from '@/types/agents';
import type {Project} from '@/types/projects';

import {receiveProject} from './project_state';

// Each opening gets a new revision, so the editor starts from the agent as just loaded.
type Editor = {agent: UserAgent; services: ServiceInfo[]; revision: number};

// Opens the project agent's settings for people the server says may manage it
// (project.can_manage_agent). The server enforces what they may change.
const ConfigureProjectAgent = ({project}: {project: Project}) => {
    const intl = useIntl();
    const dispatch = useDispatch();
    const [editor, setEditor] = useState<Editor | null>(null);
    const [show, setShow] = useState(false);
    const [loading, setLoading] = useState(false);
    const [error, setError] = useState('');
    const mounted = useRef(true);

    useEffect(() => () => {
        mounted.current = false;
    }, []);

    const open = async () => {
        setLoading(true);
        setError('');
        try {
            const [agent, services] = await Promise.all([
                getAgent(project.agent_id),
                getServices(project.agent_id),
            ]);
            if (mounted.current) {
                setEditor((current) => ({agent, services: services ?? [], revision: (current?.revision ?? 0) + 1}));
                setShow(true);
            }
        } catch {
            if (mounted.current) {
                setError(intl.formatMessage({defaultMessage: 'Could not load the agent settings. Try again.'}));
            }
        } finally {
            if (mounted.current) {
                setLoading(false);
            }
        }
    };

    const refreshProject = async () => {
        try {
            dispatch(receiveProject(await getProject(project.channel_id)));
        } catch (e) {
            console.error('Failed to refresh the project after saving its agent:', e); // eslint-disable-line no-console
        }
    };

    const reloadAgent = async () => {
        try {
            const agent = await getAgent(project.agent_id);
            if (mounted.current) {
                setEditor((current) => (current ? {...current, agent} : current));
            }
        } catch (e) {
            console.error('Failed to reload the project agent:', e); // eslint-disable-line no-console
        }
        refreshProject();
    };

    if (!project.can_manage_agent || project.state === 'ended') {
        return null;
    }

    return (
        <>
            <Button
                size='small'
                emphasis='tertiary'
                onClick={open}
                loading={loading}
                aria-haspopup='dialog'
                data-testid='project-action-configure-agent'
            >
                <FormattedMessage defaultMessage='Configure agent'/>
            </Button>
            {error && <ErrorMessage message={error}/>}
            {editor && (
                <AgentSettingsModal
                    key={editor.revision}
                    show={show}
                    agent={editor.agent}
                    services={editor.services}
                    onClose={() => setShow(false)}
                    onSaved={(agent) => {
                        setShow(false);
                        setEditor((current) => (current ? {...current, agent} : current));
                        refreshProject();
                    }}
                    onRestored={reloadAgent}
                />
            )}
        </>
    );
};

export default ConfigureProjectAgent;
