import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useToast } from "@/components/shared/Toast";
import { api, ApiError } from "./api";
import { invalidateDependencies } from "./queryInvalidation";
import { extractErrorMessage } from "./utils";

export function usePromoteDependency() {
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: api.promoteEdge,
    onSuccess: (dep) => {
      invalidateDependencies(qc);
      toast.success("Dependency declared", dep.operation_key === "*" ? "All operations" : dep.operation_key);
    },
    onError: (err) => {
      if (err instanceof ApiError && err.code === "DECLARATION_STALE") {
        invalidateDependencies(qc);
        toast.error("Already declared", "Review the existing fields on the calling service before editing.");
        return;
      }
      toast.error("Promotion failed", extractErrorMessage(err));
    },
  });
}
