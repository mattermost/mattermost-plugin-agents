import {File as NodeFile} from 'buffer';
import type {StartedTestContainer, StartedNetwork} from 'testcontainers';
import type {StartedPostgreSqlContainer} from '@testcontainers/postgresql';
import {Client4} from "@mattermost/client";
import { Client } from 'pg'
import { AgentAPIHelper, createAgentRequestFromConfigBot, type ConfigBot } from './agent-api';
import { withDeadline } from './deadline';
import { pluginAdminConfigApiFromClient } from './plugin-http';

if (typeof globalThis.File === 'undefined') {
    Object.assign(globalThis, {File: NodeFile});
}

const {GenericContainer, Network, Wait} = require('testcontainers') as typeof import('testcontainers');
const {PostgreSqlContainer} = require('@testcontainers/postgresql') as typeof import('@testcontainers/postgresql');

const defaultEmail           = "admin@example.com";
const defaultUsername        = "admin";
const defaultPassword        = "admin";
const defaultTeamName        = "test";
const defaultTeamDisplayName = "Test";
// Needs 11.11+ for plugin EvaluateAccessControl (mattermost#37509).
const defaultMattermostImage = "mattermost/mattermost-enterprise-edition:latest";
export const POSTGRES_IMAGE = "pgvector/pgvector:pg15";

// Bounds for the steps of start(); container fixtures have no overall timeout.
const NETWORK_DEADLINE_MS = 60000;
const CONTAINER_DEADLINE_MS = 5 * 60000; // covers an image pull on top of the wait strategy
const WAIT_STRATEGY_TIMEOUT_MS = 120000;
const MMCTL_DEADLINE_MS = 60000;
const ADMIN_API_DEADLINE_MS = 60000;

export function mattermostImage(): string {
    return process.env.MM_IMAGE || defaultMattermostImage;
}

type PluginConfig = Record<string, unknown>;
type PluginConfigInput = PluginConfig | {config: PluginConfig};

type PluginInstallOptions = {
    /**
     * Plugin settings written into the server configuration before the plugin is
     * enabled, where releases before the database-backed configuration kept them,
     * so the plugin's activation migrations (legacy bots to agents among them)
     * run on them.
     */
    legacySettings?: PluginConfigInput;
};

// Callers pass { config: {...} }; the admin API and PluginSettings take the inner object.
function unwrapPluginConfig(pluginConfig: PluginConfigInput): PluginConfig {
    return (pluginConfig as {config?: PluginConfig}).config ?? pluginConfig;
}

export type TownSquareChannel = {
    id: string;
    displayName: string;
    teamDisplayName: string;
};

/**
 * Looks up the default channel of `username`'s first team. Specs need its real
 * ID to build tool-call arguments that the server will accept.
 */
export async function getTownSquareChannel(
    mattermost: MattermostContainer,
    username: string,
    password: string,
): Promise<TownSquareChannel> {
    const client = await mattermost.getClient(username, password);
    const teams = await client.getMyTeams();
    const team = teams[0];
    if (!team) {
        throw new Error(`User ${username} is not a member of any team`);
    }
    const channels = await client.getMyChannels(team.id);
    const townSquare = channels.find((channel: {name: string}) => channel.name === 'town-square');

    if (!townSquare) {
        throw new Error('Could not find town-square channel');
    }

    return {
        id: townSquare.id,
        displayName: townSquare.display_name || 'Town Square',
        teamDisplayName: team.display_name || 'Test',
    };
}

// MattermostContainer represents the mattermost container type used in the module
export default class MattermostContainer {
    container: StartedTestContainer;
    pgContainer: StartedPostgreSqlContainer;
    network:     StartedNetwork;
    email: string;
    username:    string;
	password:    string;
    teamName: string;
    teamDisplayName: string;
    envs:        {[key: string]: string};
    command:    string[];
    configFile: any[];
    plugins: any[];
    private logStream: any;
    private isLogStreamClosed: boolean;

    url(): string {
        const containerPort = this.container.getMappedPort(8065)
        const host = this.container.getHost()
        return `http://${host}:${containerPort}`
    }

    db = async (): Client => {
        const port = this.pgContainer.getMappedPort(5432)
        const host = this.pgContainer.getHost()
        const database = "mattermost_test"
        const client = new Client({user: "user", password: "pass", host, port, database})
        await client.connect()
        return client
    }

    getAdminClient = async (): Promise<Client4> => {
        return this.getClient(this.username, this.password)
    }

    getClient = async (username: string, password: string): Promise<Client4> => {
        const url = this.url()
        const client = new Client4()
        client.setUrl(url)
        await client.login(username, password)
        return client
    }

    stop = async () => {
        if (this.pgContainer) {
            await this.pgContainer.stop()
        }
        if (this.container) {
            await this.container.stop()
        }
        if (this.network) {
            await this.network.stop()
        }
        if (this.logStream && !this.logStream.destroyed && !this.logStream.writableEnded) {
            this.isLogStreamClosed = true;
            await new Promise<void>((resolve) => this.logStream.end(resolve));
        }
    }

    // container.exec resolves even when the command exits non-zero, so check the exit code
    // explicitly; otherwise a failed setup step only surfaces later as an unrelated error.
    mmctl = async (...args: string[]): Promise<string> => {
        const {output, exitCode} = await withDeadline(
            `mmctl ${args.slice(0, 2).join(" ")}`,
            MMCTL_DEADLINE_MS,
            () => this.container.exec(["mmctl", "--local", ...args]),
        )
        if (exitCode !== 0) {
            throw new Error(`mmctl ${args.join(" ")} exited with code ${exitCode}: ${output.trim()}`)
        }
        return output
    }

    // "Server is listening" is logged before the local-mode socket accepts mmctl connections.
    waitForLocalMode = async (timeoutMs = 60000) => {
        const deadline = Date.now() + timeoutMs
        let lastOutput = ""
        while (Date.now() < deadline) {
            const {output, exitCode} = await withDeadline(
                "mmctl local mode probe",
                Math.max(deadline - Date.now(), 1000),
                () => this.container.exec(["mmctl", "--local", "system", "version"]),
            )
            if (exitCode === 0) {
                return
            }
            lastOutput = output.trim()
            await new Promise(resolve => setTimeout(resolve, 250))
        }
        throw new Error(`mmctl local mode not ready after ${timeoutMs}ms: ${lastOutput}`)
    }

    createAdmin = async (email: string, username: string, password: string) => {
        await this.mmctl("user", "create", "--email", email, "--username", username, "--password", password, "--system-admin", "--email-verified")
    }

    createUser = async (email: string, username: string, password: string) => {
        await this.mmctl("user", "create", "--email", email, "--username", username, "--password", password, "--email-verified")
    }

    createTeam = async (name: string, displayName: string) => {
        await this.mmctl("team", "create", "--name", name, "--display-name", displayName)
    }

    addUserToTeam = async (username: string, teamname: string) => {
        await this.mmctl("team", "users", "add", teamname, username)
    }

    /**
     * Grant manage_own_agent / manage_others_agent on system roles so plugin agents APIs
     * (GET /services, PUT /agents/:id) and the agents UI work in E2E. manage_others_agent
     * lets every admin update the agents setup creates as the admin user.
     */
    grantSelfServiceAgentPermissions = async (): Promise<void> => {
        await this.mmctl('permissions', 'add', 'system_user', 'manage_own_agent');
        await this.mmctl('permissions', 'add', 'system_admin', 'manage_own_agent');
        await this.mmctl('permissions', 'add', 'system_admin', 'manage_others_agent');
    }

    /** Undo {@link grantSelfServiceAgentPermissions} for the system_user role only (system_admin unchanged). */
    revokeManageOwnAgentFromSystemUser = async (): Promise<void> => {
        await this.mmctl('permissions', 'remove', 'system_user', 'manage_own_agent');
    }

    setSiteURL = async () => {
        await this.mmctl("config", "set", "ServiceSettings.SiteURL", this.url())
    }

    installPlugin = async (pluginPath: string, pluginID: string, pluginConfig?: PluginConfigInput, options: PluginInstallOptions = {}) => {
        await withDeadline("Copying the plugin bundle into Mattermost", MMCTL_DEADLINE_MS, () =>
            this.container.copyFilesToContainer([{source: pluginPath, target: `/tmp/plugin.tar.gz`}]))

        if (options.legacySettings) {
            await this.seedLegacyPluginSettings(pluginID, unwrapPluginConfig(options.legacySettings))
        }
        await this.mmctl("plugin", "add", "/tmp/plugin.tar.gz")
        await this.mmctl("plugin", "enable", pluginID)

        if (pluginConfig) {
            // The admin API keeps the stored legacy bots and rejects new ones, so
            // the bots a caller lists become agents through the agent API.
            const {bots, ...configData} = unwrapPluginConfig(pluginConfig);
            await withDeadline(`Applying ${pluginID} config through the admin API`, ADMIN_API_DEADLINE_MS, () =>
                this.setPluginConfig(pluginID, configData))
            const agents = (bots ?? []) as ConfigBot[];
            if (agents.length > 0) {
                await withDeadline(`Creating ${agents.length} agent(s) through the agent API`, ADMIN_API_DEADLINE_MS, () =>
                    this.createAgents(agents))
            }
        }
    }

    setPluginConfig = async (pluginID: string, config: PluginConfig) => {
        const adminClient = await this.getAdminClient();
        const api = pluginAdminConfigApiFromClient(adminClient, this.url(), pluginID);
        await api.put(config as Record<string, unknown>, { settleMs: 2000 });
    }

    /**
     * Creates the agent the legacy bot migration would make from each config
     * bot, except that the admin user owns it.
     */
    createAgents = async (bots: ConfigBot[]) => {
        const token = (await this.getAdminClient()).getToken();
        const agentApi = new AgentAPIHelper(this.url());
        for (const bot of bots) {
            await agentApi.createAgent(token, createAgentRequestFromConfigBot(bot));
        }
    }

    // Must run before the plugin is added: Mattermost's default configuration
    // enables it, so adding it activates it, and the first activation moves the
    // settings into the plugin's database and clears them from the server configuration.
    seedLegacyPluginSettings = async (pluginID: string, config: PluginConfig) => {
        const target = "/tmp/legacy-plugin-settings.json"
        const patch = {PluginSettings: {Plugins: {[pluginID]: {config}}}}
        await withDeadline("Copying the legacy plugin settings into Mattermost", MMCTL_DEADLINE_MS, () =>
            this.container.copyContentToContainer([{content: JSON.stringify(patch), target}]))
        await this.mmctl("config", "patch", target)
    }

    withEnv = (env: string, value: string): MattermostContainer => {
        this.envs[env] = value
        return this
    }

    withAdmin = (email: string, username: string, password: string): MattermostContainer => {
        this.email = email;
        this.username = username;
        this.password = password;
        return this;
    }

    withTeam = (teamName: string, teamDisplayName: string): MattermostContainer => {
        this.teamName = teamName;
        this.teamDisplayName = teamDisplayName;
        return this;
    }

    withConfigFile = (cfg: string): MattermostContainer => {
        const cfgFile = {
            source: cfg,
            target: "/etc/mattermost.json",
        }
        this.configFile.push(cfgFile)
        this.command.push("-c", "/etc/mattermost.json")
        return this
    }

    withPlugin = (pluginPath: string, pluginID: string, pluginConfig: PluginConfigInput, options: PluginInstallOptions = {}): MattermostContainer => {
        this.plugins.push({id: pluginID, path: pluginPath, config: pluginConfig, options})

        return this
    }

    constructor() {
        this.command = ["mattermost", "server"];
        const dbconn = `postgres://user:pass@db:5432/mattermost_test?sslmode=disable`;
        this.envs = {
                "MM_SQLSETTINGS_DATASOURCE":          dbconn,
                "MM_SQLSETTINGS_DRIVERNAME":          "postgres",
                "MM_SERVICESETTINGS_ENABLELOCALMODE": "true",
                "MM_PASSWORDSETTINGS_MINIMUMLENGTH":  "5",
                "MM_PLUGINSETTINGS_ENABLEUPLOADS":    "true",
                "MM_FILESETTINGS_MAXFILESIZE":        "256000000",
                "MM_LOGSETTINGS_CONSOLELEVEL":        "DEBUG",
                "MM_LOGSETTINGS_FILELEVEL":           "DEBUG",
                "MM_SERVICESETTINGS_ENABLEDEVELOPER": "true",
                "MM_SERVICESETTINGS_ENABLETESTING":   "true",
				"MM_PLUGINSETTINGS_AUTOMATICPREPACKAGEDPLUGINS": "false",
        };
        this.plugins = [];
        this.configFile = [];
        this.email = defaultEmail;
        this.username = defaultUsername;
        this.password = defaultPassword;
        this.teamName = defaultTeamName;
        this.teamDisplayName = defaultTeamDisplayName;
        this.isLogStreamClosed = false;
    }

    start = async (): Promise<MattermostContainer> => {
        const image = mattermostImage();
        const isCustomImage = !!process.env.MM_IMAGE;
        console.log(`\n🚀 Starting Mattermost container`);
        console.log(`   Image: ${image}${isCustomImage ? ' (custom via MM_IMAGE)' : ' (default)'}`);

        this.network = await withDeadline("Creating the Docker network", NETWORK_DEADLINE_MS, () => new Network().start())
        // Use pgvector image to enable semantic search functionality
        this.pgContainer = await withDeadline("Starting the postgres container", CONTAINER_DEADLINE_MS, () =>
            new PostgreSqlContainer(POSTGRES_IMAGE)
                .withExposedPorts(5432)
                .withDatabase("mattermost_test")
                .withUsername("user")
                .withPassword("pass")
                .withNetworkMode(this.network.getName())
                // The image's init scripts run against a temporary server that logs this line first.
                .withWaitStrategy(Wait.forLogMessage("database system is ready to accept connections", 2))
                .withStartupTimeout(WAIT_STRATEGY_TIMEOUT_MS)
                .withNetworkAliases("db")
                .start())

        // Enable pgvector extension in the database
        try {
            await withDeadline("Enabling the pgvector extension", MMCTL_DEADLINE_MS, async () => {
                const dbClient = await this.db()
                await dbClient.query('CREATE EXTENSION IF NOT EXISTS vector;')
                await dbClient.end()
            })
            console.log("✓ pgvector extension enabled successfully")
        } catch (error) {
            console.log("Note: Could not enable pgvector extension:", error.message)
            console.log("Semantic search features may not be available")
        }

        this.container = await withDeadline("Starting the Mattermost container", CONTAINER_DEADLINE_MS, () => new GenericContainer(image)
            .withEnvironment(this.envs)
            .withExposedPorts(8065)
            .withNetwork(this.network)
            .withNetworkAliases("mattermost")
            .withCommand(this.command)
            .withWaitStrategy(Wait.forLogMessage("Server is listening on"))
            .withStartupTimeout(WAIT_STRATEGY_TIMEOUT_MS)
            .withCopyFilesToContainer(this.configFile)
			.withLogConsumer((stream) => {
                // Create log file with timestamp
                const fs = require('fs');
                const logDir = 'logs';
                if (!fs.existsSync(logDir)){
                    fs.mkdirSync(logDir);
                }
                this.logStream = fs.createWriteStream(`${logDir}/server-logs.log`, {flags: 'a'});
                this.isLogStreamClosed = false;

                stream.on('data', (data: string | Buffer) => {
                    const logLine = String(data);

                    // Write all logs to file
                    if (this.logStream && !this.isLogStreamClosed) {
                        this.logStream.write(logLine + '\n');
                    }

                    // Only print plugin logs to console in non-CI environments
                    // In CI, this causes interleaving with Playwright test output
                    // Logs are always available in the server-logs.log artifact
                    if (!process.env.CI && logLine.includes('"plugin_id":"mattermost-ai"')) {
                        // Remove API keys and sensitive tokens from logs
                        let sanitized = logLine
                            .replace(/"apiKey":"[^"]+"/g, '"apiKey":"[REDACTED]"')
                            .replace(/"api_key":"[^"]+"/g, '"api_key":"[REDACTED]"')
                            .replace(/Authorization:\s*Bearer\s+\S+/gi, 'Authorization: Bearer [REDACTED]')
                            .replace(/sk-[a-zA-Z0-9]{20,}/g, '[REDACTED_API_KEY]')
                            .replace(/sk-ant-[a-zA-Z0-9_-]{95,}/g, '[REDACTED_ANTHROPIC_KEY]');
                        console.log(sanitized);
                    }
                });
            })
            .start())

        await this.waitForLocalMode()
        await this.setSiteURL()
        await this.createAdmin(this.email, this.username, this.password)
        await this.createTeam(this.teamName, this.teamDisplayName)
        await this.addUserToTeam(this.username, this.teamName)

        for (const plugin of this.plugins) {
            await this.installPlugin(plugin.path, plugin.id, plugin.config, plugin.options)
        }

        return this
    }
}
