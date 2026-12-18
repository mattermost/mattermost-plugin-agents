// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useCallback, useEffect, useId, useRef, useState} from 'react';
import styled from 'styled-components';
import {FormattedMessage, useIntl} from 'react-intl';

import {Button} from '@mattermost/compass-ui/components/button';
import {ErrorMessage} from '@mattermost/compass-ui/components/error-message';
import {Modal} from '@mattermost/compass-ui/components/modal';
import {SectionNotice} from '@mattermost/compass-ui/components/section-notice';
import {Spinner} from '@mattermost/compass-ui/components/spinner';

import {getMCPServerTools, getPluginConfig} from '../../client';
import {useIsLicensedFor} from '@/license';
import ConsolePolicySection from '../access_control/console_policy_section';
import {AnimatedModalShell} from '../animated_modal_shell';
import {useMCPConnectionEvents} from '../../hooks/use_mcp_connection_events';

import {LicenseChip} from './enterprise_chip';
import {BooleanItem, TextItem, ItemLabel} from './item';
import {HeaderMapEditor, KeyValueRow, KeyValueRowsEditor, newKeyValueRow} from './mcp_header_map_editor';
import MCPServerDescription from './mcp_server_description';
import MCPServerToolRow from './mcp_server_tool_row';
import {reviewToolConfigs} from './mcp_tool_review';
import {MCPServerConfig, MCPServerInfo, PersistMCPServerScope} from './mcp_types';
import {useSettingsReadOnly} from './settings_read_only';

// persistServer saves server within scope and returns it as saved.
export type PersistMCPServer = (server: MCPServerConfig, scope?: PersistMCPServerScope) => Promise<MCPServerConfig>;

export type MCPServerWizardMode =
    | {kind: 'add'}
    | {kind: 'edit'; server: MCPServerConfig};

// connectionSettings is what determines how the server is reached and as
// whom; auto-fill connects with the saved settings, so it waits for these to
// be saved.
export const connectionSettings = (server: MCPServerConfig) => JSON.stringify([
    server.baseURL || '',
    server.headers || {},
    server.clientID || '',
    server.clientSecret || '',
    server.oauthTrustID,
]);

// serverOrigin returns a server URL's origin (scheme, host, and port), or ''
// when the URL cannot be parsed.
const serverOrigin = (url: string): string => {
    try {
        const origin = new URL(url).origin;
        return origin === 'null' ? '' : origin.toLowerCase();
    } catch {
        return '';
    }
};

// originChanged mirrors the server's rule for removing saved sign-ins: a URL
// with another scheme, host, or port is another server; a path change is not.
export const originChanged = (before: string, after: string): boolean => {
    const a = serverOrigin(before);
    const b = serverOrigin(after);
    if (!a || !b) {
        return before !== after;
    }
    return a !== b;
};

// A ReauthReason is an edit that users have to sign in to the server again for:
//   - name: OAuth grants are stored under the server's name; saving a rename
//     removes them.
//   - url: saving a move to another origin removes the server's grants, which
//     were issued for the old server. A path-only change keeps them.
//   - clientID: refreshes must use the client a grant was issued to, so a
//     grant from another client cannot be renewed once its token expires.
//   - resetOAuthTrust: the next sign-in registers a new dynamic client.
// The client secret, headers, and service account headers only reconnect.
export type ReauthReason = 'name' | 'url' | 'clientID' | 'resetOAuthTrust';

const authorizationParamRows = (params?: Record<string, string>) => (
    Object.entries(params ?? {}).map(([name, value]) => newKeyValueRow(name, value))
);

// cleanAuthorizationParams trims rows and drops blank ones. A value without a
// name is kept so that validation asks for the name instead of losing it.
const cleanAuthorizationParams = (rows: KeyValueRow[]) => rows.
    map(({name, value}) => ({name: name.trim(), value: value.trim()})).
    filter(({name, value}) => name || value);

// after is the server exactly as it will be saved. Values are compared as the
// server compares them, untrimmed: a stored name with stray spaces that the
// save trims still moves its sign-ins.
export const reauthReasons = (before: MCPServerConfig, after: MCPServerConfig): ReauthReason[] => {
    const reasons: ReauthReason[] = [];
    if (before.name !== after.name) {
        reasons.push('name');
    }
    if (originChanged(before.baseURL, after.baseURL)) {
        reasons.push('url');
    }
    if ((before.clientID ?? '') !== (after.clientID ?? '')) {
        reasons.push('clientID');
    }
    if (after.resetOAuthTrust) {
        reasons.push('resetOAuthTrust');
    }
    return reasons;
};

type Props = {
    mode: MCPServerWizardMode;

    // Names of the other configured servers, which a new server must not reuse.
    existingNames: string[];
    onPersist: PersistMCPServer;
    onClose: (connectedServerName?: string) => void;
};

type Step = 'loading' | 'details' | 'skip' | 'reauth' | 'reset' | 'connect' | 'review';

type Connection =
    | {status: 'connecting'}
    | {status: 'oauth'; oauthURL: string}
    | {status: 'error'; message: string};

const emptyServer: MCPServerConfig = {
    name: '',
    enabled: true,
    baseURL: '',
    headers: {},
    description: '',
    clientID: '',
    clientSecret: '',
    authorizationParams: {},
};

const errorMessage = (err: unknown, fallback: string) => (err instanceof Error && err.message ? err.message : fallback);

const initialStep = (mode: MCPServerWizardMode): Step => (mode.kind === 'add' ? 'details' : 'loading');

const MCPServerWizard = ({mode, existingNames, onPersist, onClose}: Props) => {
    const intl = useIntl();
    const readOnly = useSettingsReadOnly();
    const trustHelpId = useId();
    const authorizationParamsErrorId = useId();
    const remoteMcpLicensed = useIsLicensedFor('remote_mcp');
    const serviceAccountLicensed = useIsLicensedFor('mcp_service_account');
    const [step, setStep] = useState<Step>(initialStep(mode));
    const [details, setDetails] = useState<MCPServerConfig>(mode.kind === 'add' ? emptyServer : mode.server);
    const [authorizationParams, setAuthorizationParams] = useState<KeyValueRow[]>(() => authorizationParamRows(mode.kind === 'add' ? {} : mode.server.authorizationParams));
    const [savedServer, setSavedServer] = useState<MCPServerConfig | null>(mode.kind === 'add' ? null : mode.server);
    const [loadError, setLoadError] = useState<string | null>(null);
    const [connection, setConnection] = useState<Connection>({status: 'connecting'});
    const [discovered, setDiscovered] = useState<MCPServerInfo | null>(null);
    const [review, setReview] = useState<MCPServerConfig | null>(null);
    const [showErrors, setShowErrors] = useState(false);

    // Set once an edit has ended sign-ins, until the admin reconnects.
    const [reconnecting, setReconnecting] = useState(false);
    const [saving, setSaving] = useState(false);
    const [saveError, setSaveError] = useState<string | null>(null);

    // Closing while a save is in flight would leave its outcome unseen.
    const requestClose = () => {
        if (!saving) {
            onClose();
        }
    };

    // Responses from a superseded discovery are ignored.
    const discoveryRef = useRef(0);

    const discover = useCallback(async (server: MCPServerConfig) => {
        if (!server.id) {
            return;
        }
        const request = ++discoveryRef.current;
        setConnection({status: 'connecting'});
        try {
            // The review starts from the server as it is saved now, not this
            // page's copy, so tool policies another admin saved since the page
            // loaded are not overwritten.
            const [info, pluginConfig]: [MCPServerInfo, any] = await Promise.all([getMCPServerTools(server.id), getPluginConfig()]);
            if (request !== discoveryRef.current) {
                return;
            }
            const stored: MCPServerConfig | undefined = pluginConfig?.mcp?.servers?.find((s: MCPServerConfig) => s.id === server.id);
            if (!stored) {
                setConnection({status: 'error', message: intl.formatMessage({defaultMessage: 'The server is no longer configured. Reload the page.'})});
                return;
            }
            if (info.error) {
                setConnection({status: 'error', message: info.error});
            } else if (info.needsOAuth && info.oauthURL) {
                setConnection({status: 'oauth', oauthURL: info.oauthURL});
            } else if (info.tools.length === 0) {
                setConnection({status: 'error', message: intl.formatMessage({defaultMessage: 'The server did not list any tools.'})});
            } else {
                setDiscovered(info);
                setReview({...stored, tool_configs: reviewToolConfigs(stored, info.tools)});
                setStep('review');
            }
        } catch (err) {
            if (request === discoveryRef.current) {
                setConnection({status: 'error', message: errorMessage(err, intl.formatMessage({defaultMessage: 'Could not list the server’s tools.'}))});
            }
        }
    }, [intl]);

    useEffect(() => {
        // An edit starts from the server as it is saved now, not this page's
        // copy, and saves only what the admin changed on top of it.
        if (mode.kind === 'edit') {
            let cancelled = false;
            getPluginConfig().then((pluginConfig: any) => {
                if (cancelled) {
                    return;
                }
                const stored: MCPServerConfig | undefined = pluginConfig?.mcp?.servers?.find((s: MCPServerConfig) => s.id === mode.server.id);
                if (!stored) {
                    setLoadError(intl.formatMessage({defaultMessage: 'The server is no longer configured. Reload the page.'}));
                    return;
                }
                setSavedServer(stored);
                setDetails(stored);
                setAuthorizationParams(authorizationParamRows(stored.authorizationParams));
                setStep('details');
            }).catch(() => {
                if (!cancelled) {
                    setLoadError(intl.formatMessage({defaultMessage: 'Could not load the server’s settings.'}));
                }
            });
            return () => {
                cancelled = true;
            };
        }
        return undefined; // eslint-disable-line no-undefined

        // Only the server the dialog opened with is loaded on mount.
    }, []); // eslint-disable-line react-hooks/exhaustive-deps

    useEffect(() => () => {
        discoveryRef.current++;
    }, []);

    // When the admin finishes signing in, the server is listed again.
    useMCPConnectionEvents(useCallback((event) => {
        if (step !== 'connect' || !savedServer || event.status !== 'connected') {
            return;
        }
        if (event.serverName === savedServer.name || event.serverOrigin === savedServer.baseURL) {
            discover(savedServer);
        }
    }, [step, savedServer, discover]));

    const trimmedName = details.name.trim();
    const trimmedURL = details.baseURL.trim();
    const trimmedClientID = (details.clientID ?? '').trim();
    const canResetTrust = mode.kind === 'edit' && savedServer?.id && !savedServer.clientID && !trimmedClientID;
    const nameError = (() => {
        if (!trimmedName) {
            return intl.formatMessage({defaultMessage: 'Enter a name for the server.'});
        }
        if (existingNames.includes(trimmedName) && trimmedName !== savedServer?.name) {
            return intl.formatMessage({defaultMessage: 'Another server already uses this name.'});
        }
        return '';
    })();
    const urlError = (/^https?:\/\/\S+$/i).test(trimmedURL) ? '' : intl.formatMessage({defaultMessage: 'Enter the server URL, starting with https:// or http://.'});
    const authorizationParamsError = (() => {
        const params = cleanAuthorizationParams(authorizationParams);
        const names = params.map(({name}) => name);
        if (names.includes('')) {
            return intl.formatMessage({defaultMessage: 'Enter a name for every authorization parameter.'});
        }
        const seen = new Set<string>();
        for (const name of names) {
            const lower = name.toLowerCase();
            if (seen.has(lower)) {
                return intl.formatMessage({defaultMessage: '{name} is set more than once.'}, {name});
            }
            seen.add(lower);
        }
        const withoutValue = params.find(({value}) => !value);
        if (withoutValue) {
            return intl.formatMessage({defaultMessage: 'Enter a value for {name}.'}, {name: withoutValue.name});
        }
        return '';
    })();
    const detailsValid = !nameError && !urlError && !authorizationParamsError;

    // editedServer is the server as the details step has it, without its tool
    // policies, which a settings save keeps as saved. A server moved to
    // another origin drops the old server's tool policies; they are reviewed again.
    const editedServer = (): MCPServerConfig => {
        const {tool_configs: toolConfigs, ...settings} = {
            ...(savedServer ?? emptyServer),
            ...details,
            name: trimmedName,
            baseURL: trimmedURL,
            clientID: trimmedClientID,
            ...(canResetTrust && step === 'reset' ? {resetOAuthTrust: true} : {}),
            authorizationParams: Object.fromEntries(cleanAuthorizationParams(authorizationParams).map(({name, value}) => [name, value])),
        };
        if (savedServer && originChanged(savedServer.baseURL, trimmedURL)) {
            return {...settings, tool_configs: []};
        }
        return mode.kind === 'add' && toolConfigs ? {...settings, tool_configs: toolConfigs} : settings;
    };

    const saveDetails = async (): Promise<MCPServerConfig | null> => {
        const server: MCPServerConfig = mode.kind === 'add' ? {...editedServer(), enabled: true} : editedServer();
        setSaving(true);
        setSaveError(null);
        try {
            const saved = await onPersist(server, mode.kind === 'add' ? 'server' : 'settings');
            setSavedServer(saved);
            setDetails(saved);
            setAuthorizationParams(authorizationParamRows(saved.authorizationParams));
            return saved;
        } catch (err) {
            setSaveError(errorMessage(err, intl.formatMessage({defaultMessage: 'Failed to save the server.'})));
            return null;
        } finally {
            setSaving(false);
        }
    };

    const handleConnect = async () => {
        setShowErrors(true);
        if (!detailsValid) {
            return;
        }
        const saved = await saveDetails();
        if (saved) {
            setStep('connect');
            discover(saved);
        }
    };

    const handleSkip = () => {
        setShowErrors(true);
        if (detailsValid) {
            setStep('skip');
        }
    };

    const handleSaveWithoutConnecting = async () => {
        if (await saveDetails()) {
            onClose();
        }
    };

    const reasons = savedServer && mode.kind === 'edit' ? reauthReasons(savedServer, editedServer()) : [];

    // An edit that ends users' sign-ins is confirmed first, then the admin
    // signs in again and reviews the tools; any other edit just saves.
    const handleEditSave = async (action: 'save' | 'reset') => {
        setShowErrors(true);
        if (!detailsValid) {
            return;
        }
        if (action === 'reset' || reasons.length > 0) {
            setSaveError(null);
            setStep(action === 'reset' ? 'reset' : 'reauth');
            return;
        }
        const saved = await saveDetails();
        if (!saved) {
            return;
        }

        // A fix made after a failed reconnect still has to connect and review.
        if (reconnecting && saved.enabled) {
            setStep('connect');
            discover(saved);
            return;
        }
        onClose();
    };

    const handleReauthConfirm = async () => {
        const saved = await saveDetails();
        if (!saved) {
            return;
        }
        if (!saved.enabled) {
            // A disabled server is not connected to; it is reviewed once enabled.
            onClose();
            return;
        }
        setReconnecting(true);
        setStep('connect');
        discover(saved);
    };

    const handleAccept = async () => {
        if (!review || !savedServer) {
            return;
        }
        setSaving(true);
        setSaveError(null);
        try {
            const saved = await onPersist({...savedServer, tool_configs: review.tool_configs}, 'tool_configs');
            onClose(saved.name);
        } catch (err) {
            setSaveError(errorMessage(err, intl.formatMessage({defaultMessage: 'Failed to save the tool policies.'})));
        } finally {
            setSaving(false);
        }
    };

    const serverName = savedServer?.name || trimmedName;
    const title = (() => {
        if (mode.kind === 'add') {
            return <FormattedMessage defaultMessage='Add remote MCP server'/>;
        }
        return (
            <FormattedMessage
                defaultMessage='Edit {serverName}'
                values={{serverName: savedServer?.name || mode.server.name}}
            />
        );
    })();

    const steps: Array<{key: Step; label: string}> = [
        {key: 'details', label: intl.formatMessage({defaultMessage: 'Server details'})},
        {key: 'connect', label: intl.formatMessage({defaultMessage: 'Connect'})},
        {key: 'review', label: intl.formatMessage({defaultMessage: 'Review tools'})},
    ];
    const currentStepIndex = steps.findIndex((s) => s.key === (step === 'skip' ? 'details' : step));

    // Auto-fill connects to the server with its saved settings, so it waits
    // until the server is saved and its connection settings are unchanged.
    const connectionSaved = Boolean(savedServer) && connectionSettings(savedServer as MCPServerConfig) === connectionSettings(details);

    const renderDetails = () => (
        <StepBody>
            <TextItem
                label={intl.formatMessage({defaultMessage: 'Name'})}
                value={details.name}
                onChange={(e) => setDetails({...details, name: e.target.value})}
                error={showErrors ? nameError : undefined} // eslint-disable-line no-undefined
                helptext={intl.formatMessage({defaultMessage: 'Shown to users and agents, including during sign-in.'})}
            />
            <TextItem
                label={intl.formatMessage({defaultMessage: 'Server URL'})}
                value={details.baseURL}
                placeholder='https://mcp.example.com/mcp'
                onChange={(e) => setDetails({...details, baseURL: e.target.value})}
                error={showErrors ? urlError : undefined} // eslint-disable-line no-undefined
            />
            {mode.kind === 'edit' && (
                <BooleanItem
                    label={intl.formatMessage({defaultMessage: 'Enable server'})}
                    value={details.enabled}
                    disableTrue={!remoteMcpLicensed}
                    extra={!remoteMcpLicensed && (
                        <LicenseChip capability='remote_mcp'/>
                    )}
                    onChange={(enabled) => setDetails({...details, enabled})}
                    helpText={intl.formatMessage({defaultMessage: 'When off, settings are kept but agents cannot use its tools.'})}
                />
            )}
            <BooleanItem
                label={intl.formatMessage({defaultMessage: 'Direct Messages Only'})}
                value={details.dmOnly ?? false}
                onChange={(dmOnly) => setDetails({...details, dmOnly})}
                helpText={intl.formatMessage({defaultMessage: 'Restricts this server to DMs; in channels, agents ask users to message them directly. Use when results may include data not all channel members should see.'})}
            />
            <MCPServerDescription
                serverID={savedServer?.id}
                description={details.description ?? ''}
                connectionSaved={connectionSaved}
                onChange={(description) => setDetails({...details, description})}
                onSuggestion={(description) => {
                    // The suggestion came from the saved connection settings; it
                    // is dropped if they were edited meanwhile.
                    const requestedWith = connectionSettings(details);
                    setDetails((current) => (connectionSettings(current) === requestedWith ? {...current, description} : current));
                }}
            />
            <FieldGroup>
                <ItemLabel as='div'>
                    <FormattedMessage defaultMessage='Headers'/>
                </ItemLabel>
                <FieldHelp>
                    <FormattedMessage defaultMessage='Optional headers sent with every request, such as an API key.'/>
                </FieldHelp>
                <HeaderMapEditor
                    headers={details.headers ?? {}}
                    onChange={(headers) => setDetails({...details, headers})}
                />
            </FieldGroup>
            <FieldGroup>
                <FieldTitleRow>
                    <ItemLabel as='div'>
                        <FormattedMessage defaultMessage='Service Account Authentication'/>
                    </ItemLabel>
                    {!serviceAccountLicensed && (
                        <LicenseChip capability='mcp_service_account'/>
                    )}
                </FieldTitleRow>
                <FieldHelp>
                    <FormattedMessage defaultMessage='Sent only for agents using service account auth (at least one header is required). Enter name and value separately (e.g., Authorization / Bearer token) without repeating the name.'/>
                </FieldHelp>
                <HeaderMapEditor
                    headers={details.serviceAccountHeaders ?? {}}
                    onChange={(serviceAccountHeaders) => setDetails({...details, serviceAccountHeaders})}
                    namePlaceholder={intl.formatMessage({defaultMessage: 'Header name (e.g. Authorization)'})}
                    valuePlaceholder={intl.formatMessage({defaultMessage: 'Header value (e.g. Bearer token)'})}
                    disableAdd={!serviceAccountLicensed}
                    disableEdit={!serviceAccountLicensed}
                />
            </FieldGroup>
            <TextItem
                label={intl.formatMessage({defaultMessage: 'OAuth client ID'})}
                value={details.clientID ?? ''}
                onChange={(e) => setDetails({...details, clientID: e.target.value})}
                helptext={intl.formatMessage({defaultMessage: 'Optional; needed only if the server lacks dynamic client registration.'})}
            />
            <TextItem
                label={intl.formatMessage({defaultMessage: 'OAuth client secret'})}
                value={details.clientSecret ?? ''}
                type='password'
                onChange={(e) => setDetails({...details, clientSecret: e.target.value})}
            />
            <FieldGroup>
                <ItemLabel as='div'>
                    <FormattedMessage defaultMessage='OAuth authorization parameters'/>
                </ItemLabel>
                <FieldHelp>
                    <FormattedMessage defaultMessage='Optional. Extra parameters added to the OAuth authorization URL, such as access_type=offline. They apply the next time a user signs in, so users who are already connected must disconnect and sign in again to get them. Do not put secrets here.'/>
                </FieldHelp>
                <KeyValueRowsEditor
                    rows={authorizationParams}
                    onChange={setAuthorizationParams}
                    nameLabel={intl.formatMessage({defaultMessage: 'Parameter name'})}
                    valueLabel={intl.formatMessage({defaultMessage: 'Parameter value'})}
                    namePlaceholder={intl.formatMessage({defaultMessage: 'Parameter name (e.g. access_type)'})}
                    valuePlaceholder={intl.formatMessage({defaultMessage: 'Parameter value (e.g. offline)'})}
                    addLabel={<FormattedMessage defaultMessage='Add Parameter'/>}
                    removeLabel={intl.formatMessage({defaultMessage: 'Remove parameter'})}
                    disabled={saving}
                    {...(showErrors && authorizationParamsError ? {ariaDescribedBy: authorizationParamsErrorId} : {})}
                />
                {showErrors && authorizationParamsError && (
                    <ErrorMessage
                        id={authorizationParamsErrorId}
                        message={authorizationParamsError}
                    />
                )}
            </FieldGroup>
            {canResetTrust && (
                <FieldGroup>
                    <FieldTitleRow>
                        <Button
                            emphasis='tertiary'
                            destructive={true}
                            size='small'
                            disabled={saving || readOnly}
                            aria-describedby={trustHelpId}
                            onClick={() => handleEditSave('reset')}
                        >
                            <FormattedMessage defaultMessage='Reset OAuth trust'/>
                        </Button>
                    </FieldTitleRow>
                    <FieldHelp id={trustHelpId}>
                        <FormattedMessage defaultMessage='Only reset trust after you verify the OAuth provider change. Everyone will need to sign in again.'/>
                    </FieldHelp>
                </FieldGroup>
            )}
            {mode.kind === 'edit' && savedServer?.id && (
                <ConsolePolicySection
                    resourceType='mcp'
                    resourceId={savedServer.id}
                    resourceDisplayName={savedServer.name}
                />
            )}
        </StepBody>
    );

    const reasonText: Record<ReauthReason, string> = {
        name: intl.formatMessage({defaultMessage: 'Renaming removes saved sign-ins, which are keyed by name.'}),
        url: intl.formatMessage({defaultMessage: 'Changing the host removes saved sign-ins and resets tool policies for re-review.'}),
        clientID: intl.formatMessage({defaultMessage: 'Changing the OAuth client ID prevents renewing existing sign-ins.'}),
        resetOAuthTrust: intl.formatMessage({defaultMessage: 'Verify the provider change before resetting OAuth trust. At the next sign-in, Mattermost will trust the OAuth server it discovers and register a new client.'}),
    };

    const renderReauth = () => (
        <StepBody>
            <SectionNotice
                type='warning'
                title={(
                    <FormattedMessage
                        defaultMessage='Users will have to sign in to {serverName} again'
                        values={{serverName: trimmedName}}
                    />
                )}
                description={(
                    <ReasonList>
                        {reasons.map((reason) => (
                            <li key={reason}>{reasonText[reason]}</li>
                        ))}
                    </ReasonList>
                )}
            />
            {step === 'reset' && (
                <ReviewIntro>
                    <FormattedMessage defaultMessage='Resetting trust also saves any other changes you made to this server.'/>
                </ReviewIntro>
            )}
            {details.enabled && (
                <ReviewIntro>
                    <FormattedMessage defaultMessage='After saving, sign in to verify the connection and review tools.'/>
                </ReviewIntro>
            )}
        </StepBody>
    );

    const renderSkip = () => (
        <StepBody>
            <SectionNotice
                type='warning'
                title={<FormattedMessage defaultMessage='Save without reviewing tools?'/>}
                description={(
                    <FormattedMessage
                        defaultMessage='{serverName} will be saved without testing OAuth or reviewing tools. Unreviewed tools default to Ask Every Time (unless Mattermost has curated defaults). You can review tools later in the Tools tab.'
                        values={{serverName}}
                    />
                )}
            />
        </StepBody>
    );

    const renderConnect = () => {
        switch (connection.status) {
        case 'connecting':
            return (
                <ConnectingRow role='status'>
                    <Spinner
                        size='24'
                        aria-hidden={true}
                    />
                    <FormattedMessage
                        defaultMessage='Connecting to {serverName} and listing its tools…'
                        values={{serverName}}
                    />
                </ConnectingRow>
            );
        case 'oauth':
            return (
                <SectionNotice
                    type='info'
                    title={(
                        <FormattedMessage
                            defaultMessage='Sign in to {serverName}'
                            values={{serverName}}
                        />
                    )}
                    description={<FormattedMessage defaultMessage='Sign in to test OAuth and list tools. This connects only your account; each user signs in separately.'/>}
                    primaryButtonLabel={<FormattedMessage defaultMessage='Sign in'/>}
                    onPrimaryAction={() => window.open(connection.oauthURL, '_blank', 'noopener,noreferrer')}
                    secondaryButtonLabel={<FormattedMessage defaultMessage='Check again'/>}
                    onSecondaryAction={() => savedServer && discover(savedServer)}
                />
            );
        case 'error':
            return (
                <SectionNotice
                    type='danger'
                    title={(
                        <FormattedMessage
                            defaultMessage='Could not connect to {serverName}'
                            values={{serverName}}
                        />
                    )}
                    description={connection.message}
                    primaryButtonLabel={<FormattedMessage defaultMessage='Try again'/>}
                    onPrimaryAction={() => savedServer && discover(savedServer)}
                    secondaryButtonLabel={<FormattedMessage defaultMessage='Edit details'/>}
                    onSecondaryAction={() => setStep('details')}
                />
            );
        default:
            return null;
        }
    };

    const renderReview = () => discovered && review && (
        <StepBody>
            <ReviewIntro>
                <FormattedMessage defaultMessage='Review tool approval policies before saving. Server-marked read-only tools are pre-set to Auto Run (DM); others ask first.'/>
            </ReviewIntro>
            <MCPServerToolRow
                server={discovered}
                serverConfig={review}
                onServerConfigChange={setReview}
                reviewing={true}
            />
        </StepBody>
    );

    const footer = (() => {
        switch (step) {
        case 'loading':
            return (
                <Button
                    emphasis='tertiary'
                    onClick={requestClose}
                >
                    <FormattedMessage defaultMessage='Cancel'/>
                </Button>
            );
        case 'details':
            if (mode.kind === 'edit') {
                return (
                    <>
                        <Button
                            emphasis='tertiary'
                            onClick={requestClose}
                            disabled={saving}
                        >
                            <FormattedMessage defaultMessage='Cancel'/>
                        </Button>
                        <Button
                            emphasis='primary'
                            onClick={() => handleEditSave('save')}
                            disabled={saving}
                        >
                            <FormattedMessage defaultMessage='Save'/>
                        </Button>
                    </>
                );
            }
            return (
                <>
                    <Button
                        emphasis='tertiary'
                        onClick={requestClose}
                        disabled={saving}
                    >
                        <FormattedMessage defaultMessage='Cancel'/>
                    </Button>
                    <Button
                        emphasis='secondary'
                        onClick={handleSkip}
                        disabled={saving}
                    >
                        <FormattedMessage defaultMessage='Skip connecting'/>
                    </Button>
                    <Button
                        emphasis='primary'
                        onClick={handleConnect}
                        disabled={saving}
                    >
                        <FormattedMessage defaultMessage='Save and connect'/>
                    </Button>
                </>
            );
        case 'skip':
            return (
                <>
                    <Button
                        emphasis='tertiary'
                        onClick={() => setStep('details')}
                        disabled={saving}
                    >
                        <FormattedMessage defaultMessage='Back'/>
                    </Button>
                    <Button
                        emphasis='primary'
                        onClick={handleSaveWithoutConnecting}
                        disabled={saving}
                    >
                        <FormattedMessage defaultMessage='Save without connecting'/>
                    </Button>
                </>
            );
        case 'reset':
        case 'reauth':
            return (
                <>
                    <Button
                        emphasis='tertiary'
                        onClick={() => setStep('details')}
                        disabled={saving}
                    >
                        <FormattedMessage defaultMessage='Back'/>
                    </Button>
                    <Button
                        emphasis='primary'
                        destructive={true}
                        onClick={handleReauthConfirm}
                        disabled={saving || readOnly}
                    >
                        {step === 'reset' ? (
                            <FormattedMessage defaultMessage='Reset trust'/>
                        ) : (
                            <FormattedMessage defaultMessage='Save and sign in again'/>
                        )}
                    </Button>
                </>
            );
        case 'connect':
            return (
                <Button
                    emphasis='tertiary'
                    onClick={requestClose}
                    disabled={saving}
                >
                    <FormattedMessage defaultMessage='Finish later'/>
                </Button>
            );
        case 'review':
            return (
                <>
                    <Button
                        emphasis='tertiary'
                        onClick={requestClose}
                        disabled={saving}
                    >
                        <FormattedMessage defaultMessage='Finish later'/>
                    </Button>
                    <Button
                        emphasis='primary'
                        onClick={handleAccept}
                        disabled={saving}
                    >
                        <FormattedMessage defaultMessage='Accept and save'/>
                    </Button>
                </>
            );
        default:
            return null;
        }
    })();

    return (
        <AnimatedModalShell
            show={true}
            onBackdropClick={requestClose}
        >
            <Sheet>
                <Modal
                    open={true}
                    closeOnEscape={false}
                    size='large'
                    title={title}
                    onClose={requestClose}
                    closeLabel={intl.formatMessage({defaultMessage: 'Close'})}
                    footer={footer}
                    headerSlot={mode.kind === 'add' ? (
                        <Stepper aria-label={intl.formatMessage({defaultMessage: 'Steps'})}>
                            {steps.map((s, index) => (
                                <StepItem
                                    key={s.key}
                                    aria-current={index === currentStepIndex ? 'step' : undefined} // eslint-disable-line no-undefined
                                    $state={(() => {
                                        if (index === currentStepIndex) {
                                            return 'current';
                                        }
                                        return index < currentStepIndex ? 'done' : 'todo';
                                    })()}
                                >
                                    <StepNumber>{index + 1}</StepNumber>
                                    {s.label}
                                </StepItem>
                            ))}
                        </Stepper>
                    ) : null}
                >
                    <Body>
                        {saveError && (
                            <SectionNotice
                                type='danger'
                                title={saveError}
                            />
                        )}
                        {loadError && (
                            <SectionNotice
                                type='danger'
                                title={loadError}
                            />
                        )}
                        {step === 'loading' && !loadError && (
                            <ConnectingRow role='status'>
                                <Spinner
                                    size='24'
                                    aria-hidden={true}
                                />
                                <FormattedMessage defaultMessage='Loading the server’s settings…'/>
                            </ConnectingRow>
                        )}
                        {step === 'details' && renderDetails()}
                        {step === 'skip' && renderSkip()}
                        {(step === 'reauth' || step === 'reset') && renderReauth()}
                        {step === 'connect' && renderConnect()}
                        {step === 'review' && renderReview()}
                    </Body>
                </Modal>
            </Sheet>
        </AnimatedModalShell>
    );
};

const Sheet = styled.div`
    display: flex;
    max-width: calc(100vw - 32px);
    max-height: calc(100vh - 64px);
`;

const Body = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-m);
`;

const StepBody = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-m);
`;

const FieldGroup = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xs);
`;

const FieldTitleRow = styled.div`
    display: flex;
    align-items: center;
    gap: var(--spacing-xs);
`;

const ReasonList = styled.ul`
    margin: 0;
    padding-left: var(--spacing-l);
`;

const FieldHelp = styled.div`
    font-size: var(--font-size-75);
    line-height: var(--line-height-75);
    color: rgba(var(--center-channel-color-rgb), 0.75);
`;

const ReviewIntro = styled.p`
    margin: 0;
    font-size: var(--font-size-100);
    line-height: var(--line-height-100);
    color: rgba(var(--center-channel-color-rgb), 0.75);
`;

const ConnectingRow = styled.div`
    display: flex;
    align-items: center;
    gap: var(--spacing-s);
    padding: var(--spacing-l) 0;
    color: rgba(var(--center-channel-color-rgb), 0.75);
`;

const Stepper = styled.ol`
    display: flex;
    gap: var(--spacing-l);
    margin: var(--spacing-s) 0 0;
    padding: 0;
    list-style: none;
`;

const StepItem = styled.li<{$state: 'done' | 'current' | 'todo'}>`
    display: flex;
    align-items: center;
    gap: var(--spacing-xs);
    font-size: var(--font-size-75);
    font-weight: ${(props) => (props.$state === 'current' ? 'var(--font-weight-semibold)' : 'var(--font-weight-regular)')};
    color: ${(props) => (props.$state === 'todo' ? 'rgba(var(--center-channel-color-rgb), 0.56)' : 'var(--center-channel-color)')};
`;

const StepNumber = styled.span`
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: var(--spacing-l);
    height: var(--spacing-l);
    border-radius: var(--radius-full);
    background: rgba(var(--center-channel-color-rgb), 0.08);
    font-size: var(--font-size-75);

    li[aria-current='step'] > & {
        background: var(--button-bg);
        color: var(--button-color);
    }
`;

export default MCPServerWizard;
