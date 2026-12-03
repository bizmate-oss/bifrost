// Add-on: scoped management API keys. Served by addons/apikeys; no upstream tag is used, so the
// list is refetched explicitly after a change.
import { baseApi } from "./baseApi";

export interface ManagementAPIKey {
	id: string;
	name: string;
	key_prefix: string;
	permissions: string[];
	expires_at?: string;
	created_at: string;
}

export interface CreateManagementAPIKeyRequest {
	name: string;
	permissions: string[];
	expires_at?: string;
}

export const addonApiKeysApi = baseApi.injectEndpoints({
	endpoints: (builder) => ({
		getManagementAPIKeys: builder.query<{ api_keys: ManagementAPIKey[] }, void>({
			query: () => ({ url: "/api-keys" }),
		}),
		createManagementAPIKey: builder.mutation<{ api_key: ManagementAPIKey; key: string }, CreateManagementAPIKeyRequest>({
			query: (body) => ({ url: "/api-keys", method: "POST", body }),
		}),
		deleteManagementAPIKey: builder.mutation<void, string>({
			query: (id) => ({ url: `/api-keys/${encodeURIComponent(id)}`, method: "DELETE" }),
		}),
	}),
});

export const { useGetManagementAPIKeysQuery, useCreateManagementAPIKeyMutation, useDeleteManagementAPIKeyMutation } = addonApiKeysApi;
