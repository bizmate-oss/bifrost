// Add-on overlay: replaces the OSS "contact us" API keys page with the scoped API key manager.
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { getLocale } from "@/lib/i18n";
import { getErrorMessage, useGetCoreConfigQuery } from "@/lib/store";
import {
	useCreateManagementAPIKeyMutation,
	useDeleteManagementAPIKeyMutation,
	useGetManagementAPIKeysQuery,
} from "@/lib/store/apis/addonApiKeysApi";
import { useCopyToClipboard } from "@/hooks/useCopyToClipboard";
import { getExampleBaseUrl } from "@/lib/utils/port";
import { Link } from "@tanstack/react-router";
import { Copy, InfoIcon, Trash2 } from "lucide-react";
import { FormEvent, useMemo, useState } from "react";
import { Trans, useTranslation } from "react-i18next";
import { toast } from "sonner";

// ManagementAPIKeysManager lists, creates and deletes scoped management API keys.
function ManagementAPIKeysManager() {
	const { t } = useTranslation("config");
	const { data, isLoading, refetch } = useGetManagementAPIKeysQuery();
	const [createKey, { isLoading: isCreating }] = useCreateManagementAPIKeyMutation();
	const [deleteKey] = useDeleteManagementAPIKeyMutation();
	const { copy } = useCopyToClipboard();
	const [name, setName] = useState("");
	const [permissions, setPermissions] = useState("*:read");
	const [expiresOn, setExpiresOn] = useState("");
	const [newKey, setNewKey] = useState("");

	const onCreate = async (e: FormEvent) => {
		e.preventDefault();
		const perms = permissions
			.split(",")
			.map((p) => p.trim())
			.filter(Boolean);
		try {
			const res = await createKey({
				name: name.trim(),
				permissions: perms,
				expires_at: expiresOn || undefined,
			}).unwrap();
			setNewKey(res.key);
			setName("");
			refetch();
		} catch (err) {
			toast.error(getErrorMessage(err));
		}
	};

	const onDelete = async (id: string) => {
		try {
			await deleteKey(id).unwrap();
			refetch();
			toast.success(t("apiKeys.deleted"));
		} catch (err) {
			toast.error(getErrorMessage(err));
		}
	};

	const formatDate = (value?: string) => (value ? new Date(value).toLocaleDateString(getLocale()) : t("apiKeys.never"));

	return (
		<div className="space-y-4 rounded-md border p-4" data-testid="api-keys-manager">
			<div>
				<h2 className="text-lg font-semibold">{t("apiKeys.manageTitle")}</h2>
				<p className="text-muted-foreground text-sm">{t("apiKeys.manageDescription")}</p>
			</div>
			<form onSubmit={onCreate} className="grid gap-3 md:grid-cols-[1fr_2fr_auto_auto] md:items-end">
				<div className="space-y-1">
					<Label htmlFor="api-key-name">{t("apiKeys.name")}</Label>
					<Input
						id="api-key-name"
						data-testid="api-key-name-input"
						value={name}
						onChange={(e) => setName(e.target.value)}
						placeholder={t("apiKeys.namePlaceholder")}
						required
					/>
				</div>
				<div className="space-y-1">
					<Label htmlFor="api-key-permissions">{t("apiKeys.permissions")}</Label>
					<Input
						id="api-key-permissions"
						data-testid="api-key-permissions-input"
						value={permissions}
						onChange={(e) => setPermissions(e.target.value)}
						placeholder={t("apiKeys.permissionsPlaceholder")}
						required
					/>
				</div>
				<div className="space-y-1">
					<Label htmlFor="api-key-expires">{t("apiKeys.expiresOn")}</Label>
					<Input
						id="api-key-expires"
						data-testid="api-key-expires-input"
						type="date"
						value={expiresOn}
						onChange={(e) => setExpiresOn(e.target.value)}
					/>
				</div>
				<Button type="submit" disabled={isCreating} data-testid="api-key-create-button">
					{t("apiKeys.create")}
				</Button>
			</form>
			{newKey && (
				<Alert data-testid="api-key-created-alert">
					<AlertDescription className="space-y-2">
						<p>{t("apiKeys.createdNotice")}</p>
						<div className="flex items-center gap-2">
							<code className="bg-muted rounded px-2 py-1 font-mono text-sm break-all" data-testid="api-key-created-value">
								{newKey}
							</code>
							<Button
								variant="ghost"
								size="sm"
								onClick={() => copy(newKey)}
								aria-label={t("apiKeys.copy")}
								data-testid="api-key-copy-button"
							>
								<Copy className="h-4 w-4" />
							</Button>
						</div>
					</AlertDescription>
				</Alert>
			)}
			{isLoading ? (
				<div>{t("apiKeys.loading")}</div>
			) : !data?.api_keys.length ? (
				<p className="text-muted-foreground text-sm" data-testid="api-keys-empty">
					{t("apiKeys.noKeys")}
				</p>
			) : (
				<Table data-testid="api-keys-table">
					<TableHeader>
						<TableRow>
							<TableHead>{t("apiKeys.name")}</TableHead>
							<TableHead>{t("apiKeys.key")}</TableHead>
							<TableHead>{t("apiKeys.permissions")}</TableHead>
							<TableHead>{t("apiKeys.expires")}</TableHead>
							<TableHead>{t("apiKeys.createdAt")}</TableHead>
							<TableHead />
						</TableRow>
					</TableHeader>
					<TableBody>
						{data.api_keys.map((key) => (
							<TableRow key={key.id} data-testid={`api-key-row-${key.id}`}>
								<TableCell>{key.name}</TableCell>
								<TableCell className="font-mono text-xs">{key.key_prefix}…</TableCell>
								<TableCell className="space-x-1">
									{key.permissions.map((p) => (
										<Badge key={p} variant="secondary">
											{p}
										</Badge>
									))}
								</TableCell>
								<TableCell>{formatDate(key.expires_at)}</TableCell>
								<TableCell>{formatDate(key.created_at)}</TableCell>
								<TableCell>
									<Button
										variant="ghost"
										size="sm"
										onClick={() => onDelete(key.id)}
										aria-label={t("apiKeys.delete")}
										data-testid={`api-key-delete-button-${key.id}`}
									>
										<Trash2 className="h-4 w-4" />
									</Button>
								</TableCell>
							</TableRow>
						))}
					</TableBody>
				</Table>
			)}
		</div>
	);
}

export default function APIKeysView() {
	const { t } = useTranslation("config");
	const { data: bifrostConfig, isLoading } = useGetCoreConfigQuery({ fromDB: true });
	const isAuthConfigure = useMemo(() => {
		return bifrostConfig?.auth_config?.is_enabled;
	}, [bifrostConfig]);

	const curlExample = `# Base64 encode your username:password
# Example: echo -n "username:password" | base64
curl --location '${getExampleBaseUrl()}/v1/chat/completions'
--header 'Content-Type: application/json' 
--header 'Accept: application/json' 
--header 'Authorization: Basic <base64_encoded_username:password>' 
--data '{ 
  "model": "openai/gpt-4", 
  "messages": [ 
    { 
      "role": "user", 
      "content": "explain big bang?" 
    } 
  ] 
}'`;

	const { copy: copyToClipboard } = useCopyToClipboard();

	if (isLoading) {
		return <div>{t("apiKeys.loading")}</div>;
	}
	if (!isAuthConfigure) {
		return (
			<Alert variant="default">
				<InfoIcon className="text-muted h-4 w-4" />
				<AlertDescription>
					<p className="text-md text-muted-foreground">
						{t("apiKeys.needSecurity")}{" "}
						<Link to="/workspace/config/security" className="text-md text-primary underline">
							{t("apiKeys.configureSecurity")}
						</Link>
						.<br />
						<br />
						{t("apiKeys.needSecurityAfter")}
					</p>
				</AlertDescription>
			</Alert>
		);
	}

	const codeTag = <code className="bg-muted rounded px-1 py-0.5 text-sm" />;
	const isInferenceAuthDisabled = !(bifrostConfig?.client_config?.enforce_auth_on_inference ?? false);

	return (
		<div className="mx-auto w-full max-w-4xl space-y-4">
			<Alert variant="default">
				<InfoIcon className="text-muted h-4 w-4" />
				<AlertDescription>
					<p className="text-md text-muted-foreground">
						{isInferenceAuthDisabled ? (
							<Trans t={t} i18nKey="apiKeys.inferenceAuthDisabled" components={{ strong: <strong />, code: codeTag }} />
						) : (
							<Trans t={t} i18nKey="apiKeys.useBasicAuth" components={{ code: codeTag }} />
						)}
					</p>
					{!isInferenceAuthDisabled && (
						<>
							<br />
							<p className="text-md text-muted-foreground">
								<strong>{t("apiKeys.example")}</strong>
							</p>

							<div className="relative mt-2 w-full min-w-0 overflow-x-auto">
								<Button variant="ghost" size="sm" onClick={() => copyToClipboard(curlExample)} className="absolute top-2 right-2 z-10 h-8">
									<Copy className="h-4 w-4" />
								</Button>
								<pre className="bg-muted min-w-max rounded p-3 pr-12 font-mono text-sm whitespace-pre">{curlExample}</pre>
							</div>
						</>
					)}
				</AlertDescription>
			</Alert>

			<ManagementAPIKeysManager />
		</div>
	);
}