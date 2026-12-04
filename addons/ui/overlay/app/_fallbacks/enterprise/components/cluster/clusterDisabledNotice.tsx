// Add-on: shown on the cluster pages when this node runs without clustering.
import { Alert, AlertDescription } from "@/components/ui/alert";
import { InfoIcon } from "lucide-react";
import { Trans, useTranslation } from "react-i18next";

export default function ClusterDisabledNotice() {
	const { t } = useTranslation("config");
	return (
		<Alert data-testid="cluster-disabled-notice">
			<InfoIcon className="h-4 w-4" />
			<AlertDescription>
				<Trans t={t} i18nKey="addonCluster.disabled" components={{ code0: <code className="font-mono" /> }} />
			</AlertDescription>
		</Alert>
	);
}
