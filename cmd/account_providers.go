package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/provider"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/fastclaw-ai/weclaw/internal/vault"
	"github.com/spf13/cobra"
)

var (
	accountProviderKey string
	accountProviderURL string
)

func init() {
	accountsSetupCmd := &cobra.Command{
		Use:   "setup <账号编号>",
		Short: "交互式配置服务商、API Key 和默认模型",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseAccountID(args[0])
			if err != nil {
				return err
			}
			return runInteractiveAccountSetup(cmd, id)
		},
	}
	accountsProviderCmd := &cobra.Command{Use: "provider", Short: "管理账号服务商"}
	accountsProviderListCmd := &cobra.Command{
		Use:   "list <账号编号>",
		Short: "查看可配置服务商和当前状态",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseAccountID(args[0])
			if err != nil {
				return err
			}
			return runAccountProviderList(cmd.OutOrStdout(), id)
		},
	}
	accountsProviderSetCmd := &cobra.Command{
		Use:   "set <账号编号> <服务商ID>",
		Short: "启用服务商并保存独立 Key",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseAccountID(args[0])
			if err != nil {
				return err
			}
			return runAccountProviderSet(id, args[1], accountProviderKey, accountProviderURL)
		},
	}
	accountsProviderSetCmd.Flags().StringVar(&accountProviderKey, "key", "", "API Key；省略时安全提示输入")
	accountsProviderSetCmd.Flags().StringVar(&accountProviderURL, "endpoint", "", "自定义 OpenAI 兼容完整地址")
	accountsProviderOffCmd := &cobra.Command{
		Use:   "unset <账号编号> <服务商ID>",
		Short: "停用服务商并删除该账号的 Key",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseAccountID(args[0])
			if err != nil {
				return err
			}
			return runAccountProviderUnset(id, args[1])
		},
	}
	accountsProviderCmd.AddCommand(accountsProviderListCmd, accountsProviderSetCmd, accountsProviderOffCmd)

	accountsModelCmd := &cobra.Command{Use: "model", Short: "管理账号模型"}
	accountsModelListCmd := &cobra.Command{
		Use:   "list <账号编号> [服务商ID]",
		Short: "查看账号可用模型",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseAccountID(args[0])
			if err != nil {
				return err
			}
			providerID := ""
			if len(args) > 1 {
				providerID = args[1]
			}
			return runAccountModelList(cmd.OutOrStdout(), id, providerID)
		},
	}
	accountsModelAddCmd := &cobra.Command{
		Use:   "add <账号编号> <服务商ID> <模型名称> [显示名]",
		Short: "手动添加免费模型",
		Args:  cobra.RangeArgs(3, 4),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseAccountID(args[0])
			if err != nil {
				return err
			}
			display := ""
			if len(args) > 3 {
				display = args[3]
			}
			return runAccountModelAdd(id, args[1], args[2], display)
		},
	}
	accountsModelRemoveCmd := &cobra.Command{
		Use:   "remove <账号编号> <服务商ID> <模型名称>",
		Short: "删除账号模型",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseAccountID(args[0])
			if err != nil {
				return err
			}
			return runAccountModelRemove(id, args[1], args[2])
		},
	}
	accountsModelUseCmd := &cobra.Command{
		Use:   "use <账号编号> <服务商ID> <模型名称>",
		Short: "设置账号服务商默认模型",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseAccountID(args[0])
			if err != nil {
				return err
			}
			return runAccountModelUse(id, args[1], args[2])
		},
	}
	accountsModelCmd.AddCommand(accountsModelListCmd, accountsModelAddCmd, accountsModelRemoveCmd, accountsModelUseCmd)
	accountsCmd.AddCommand(accountsSetupCmd, accountsProviderCmd, accountsModelCmd)
}

type accountServices struct {
	db      *store.DB
	vault   *vault.Vault
	catalog *provider.Catalog
	account store.Account
}

func openAccountServices(accountID int64) (*accountServices, error) {
	db, err := openAccountStore()
	if err != nil {
		return nil, err
	}
	if err := syncStoredAccounts(db); err != nil {
		db.Close()
		return nil, err
	}
	account, ok, err := db.GetAccount(accountID)
	if err != nil {
		db.Close()
		return nil, err
	}
	if !ok {
		db.Close()
		return nil, fmt.Errorf("账号 %d 不存在", accountID)
	}
	secretVault, err := vault.Open(weclawDir())
	if err != nil {
		db.Close()
		return nil, err
	}
	return &accountServices{db: db, vault: secretVault, catalog: provider.Default(), account: account}, nil
}

func (s *accountServices) Close() {
	if s != nil && s.db != nil {
		_ = s.db.Close()
	}
}

func runInteractiveAccountSetup(cmd *cobra.Command, accountID int64) error {
	services, err := openAccountServices(accountID)
	if err != nil {
		return err
	}
	defer services.Close()
	reader := bufio.NewReader(cmd.InOrStdin())
	providers := services.catalog.List()
	fmt.Fprintf(cmd.OutOrStdout(), "账号 %d：%s\n\n可选服务商：\n", services.account.ID, services.account.DisplayName)
	for i, p := range providers {
		fmt.Fprintf(cmd.OutOrStdout(), "  %2d. %s\n", i+1, p.DisplayName)
	}
	fmt.Fprint(cmd.OutOrStdout(), "\n输入编号（回车取消）：")
	choice, err := reader.ReadString('\n')
	if err != nil || strings.TrimSpace(choice) == "" {
		return err
	}
	index, err := strconv.Atoi(strings.TrimSpace(choice))
	if err != nil || index < 1 || index > len(providers) {
		return fmt.Errorf("无效编号")
	}
	chosen := providers[index-1]
	fmt.Fprintf(cmd.OutOrStdout(), "\n服务商：%s\n协议：%s\n", chosen.DisplayName, protocolLabel(chosen.Protocol))
	endpoint := accountProviderURL
	if endpoint == "" && chosen.ID == "custom" {
		fmt.Fprint(cmd.OutOrStdout(), "请输入 OpenAI 兼容接口地址（可粘贴 base URL）：")
		endpoint, err = reader.ReadString('\n')
		if err != nil {
			return err
		}
		endpoint = strings.TrimSpace(endpoint)
	}
	apiKey := accountProviderKey
	if apiKey == "" {
		apiKey, err = readSecret(fmt.Sprintf("请输入 %s API Key（不会回显）：", chosen.DisplayName))
		if err != nil {
			return err
		}
	}
	material, err := persistAccountProvider(services, chosen.ID, endpoint, apiKey)
	if err != nil {
		return err
	}
	secret := material
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	fmt.Fprintln(cmd.OutOrStdout(), "\n正在查询模型列表……")
	configured, ok, err := services.db.GetAccountProvider(accountID, chosen.ID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("服务商配置保存失败")
	}
	models, _, err := listAccountProviderModels(ctx, services, chosen.ID, configured.Endpoint)
	if err != nil {
		fmt.Fprintf(cmd.OutOrStdout(), "模型列表查询失败：%v\n可免费额度中的模型稍后手动添加。\n", err)
	} else {
		for i, model := range models {
			fmt.Fprintf(cmd.OutOrStdout(), "  %2d. %s（%s）\n", i+1, model.ID, model.DisplayName)
			if _, err := services.db.AddAccountModel(accountID, chosen.ID, model.ID, model.DisplayName, "discovered"); err != nil {
				return err
			}
		}
	}
	fmt.Fprint(cmd.OutOrStdout(), "\n输入要设为默认模型的名称（回车跳过）：")
	defaultModel, err := reader.ReadString('\n')
	if err != nil {
		return err
	}
	if defaultModel = strings.TrimSpace(defaultModel); defaultModel != "" {
		if _, err := services.db.AddAccountModel(accountID, chosen.ID, defaultModel, defaultModel, "manual"); err != nil {
			return err
		}
		if err := services.db.SetAccountModelSelection(accountID, chosen.ID, defaultModel); err != nil {
			return err
		}
		if err := services.db.SetAccountDefaultAgent(accountID, chosen.ID); err != nil {
			return err
		}
		if err := services.db.SetAccountAutoSearch(accountID, true); err != nil {
			return err
		}
	}
	fmt.Fprintf(cmd.OutOrStdout(), "服务商 %s 已配置完成；Key 指纹：%s\n", chosen.DisplayName, services.vault.FingerprintDisplay(secret.Fingerprint))
	return nil
}

func persistAccountProvider(services *accountServices, providerID, endpoint, apiKey string) (vault.Material, error) {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return vault.Material{}, errors.New("API Key 不能为空")
	}
	chosen, ok := services.catalog.Lookup(providerID)
	if !ok {
		return vault.Material{}, fmt.Errorf("服务商 %s 不在首批目录中", providerID)
	}
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		endpoint = chosen.Endpoint
	}
	if endpoint == "" && chosen.ID != "custom" {
		return vault.Material{}, fmt.Errorf("服务商 %s 缺少默认接口地址", chosen.DisplayName)
	}
	if chosen.ID == "custom" && endpoint == "" {
		return vault.Material{}, errors.New("自定义服务商必须填写接口地址")
	}
	chatURL, err := provider.NormalizeChatEndpoint(chosen.ID, endpoint)
	if err != nil {
		return vault.Material{}, err
	}
	material, err := services.vault.Encrypt(services.account.ID, chosen.ID, apiKey)
	if err != nil {
		return vault.Material{}, err
	}
	if err := services.db.SetAccountSecret(services.account.ID, chosen.ID, material); err != nil {
		return vault.Material{}, err
	}
	if _, err := services.db.UpsertAccountProvider(services.account.ID, chosen.ID, chatURL, chosen.Protocol, true); err != nil {
		return vault.Material{}, err
	}
	return material, nil
}

func runAccountProviderList(out io.Writer, accountID int64) error {
	services, err := openAccountServices(accountID)
	if err != nil {
		return err
	}
	defer services.Close()
	configured, err := services.db.ListAccountProviders(accountID)
	if err != nil {
		return err
	}
	byID := make(map[string]store.AccountProvider, len(configured))
	for _, item := range configured {
		byID[item.ProviderID] = item
	}
	fmt.Fprintf(out, "账号 %d 的服务商配置：\n", accountID)
	for _, item := range services.catalog.List() {
		providerItem, hasProvider := byID[item.ID]
		_, hasKey, keyErr := services.db.GetAccountSecretFingerprint(accountID, item.ID)
		if keyErr != nil {
			return keyErr
		}
		status := "未配置"
		if hasProvider && hasKey {
			status = "已启用"
			if !providerItem.Enabled {
				status = "已停用"
			}
		} else if hasKey {
			status = "已有 Key"
		}
		region := "国际"
		if item.Domestic {
			region = "国内"
		}
		fmt.Fprintf(out, "- %s [%s]：%s\n", item.DisplayName, region, status)
	}
	return nil
}

func runAccountProviderSet(accountID int64, providerID, apiKey, endpoint string) error {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		key, err := readSecret(fmt.Sprintf("请输入 %s API Key：", providerID))
		if err != nil {
			return err
		}
		apiKey = key
	}
	services, err := openAccountServices(accountID)
	if err != nil {
		return err
	}
	defer services.Close()
	material, err := persistAccountProvider(services, providerID, endpoint, apiKey)
	if err != nil {
		return err
	}
	fmt.Printf("账号 %d 的服务商 %s 已配置；Key 指纹：%s\n", accountID, providerID, services.vault.FingerprintDisplay(material.Fingerprint))
	return nil
}

func runAccountProviderUnset(accountID int64, providerID string) error {
	services, err := openAccountServices(accountID)
	if err != nil {
		return err
	}
	defer services.Close()
	if err := services.db.DeleteAccountProvider(accountID, providerID); err != nil {
		return err
	}
	fmt.Printf("账号 %d 的服务商 %s 已停用并删除本地 Key。\n", accountID, providerID)
	return nil
}

func runAccountModelList(out io.Writer, accountID int64, providerID string) error {
	services, err := openAccountServices(accountID)
	if err != nil {
		return err
	}
	defer services.Close()
	ids := []string{}
	if providerID != "" {
		ids = append(ids, providerID)
	} else {
		items, err := services.db.ListAccountProviders(accountID)
		if err != nil {
			return err
		}
		for _, item := range items {
			ids = append(ids, item.ProviderID)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		models, err := services.db.ListAccountModels(accountID, id)
		if err != nil {
			return err
		}
		selection, _, _ := services.db.GetAccountModelSelection(accountID, id)
		fmt.Fprintf(out, "\n%s：\n", id)
		if len(models) == 0 {
			fmt.Fprintln(out, "  暂无模型")
			continue
		}
		for _, model := range models {
			mark := "  "
			if strings.EqualFold(selection, model.Model) {
				mark = "* "
			}
			name := model.DisplayName
			if name == "" {
				name = model.Model
			}
			fmt.Fprintf(out, "  %s%s（%s）\n", mark, model.Model, name)
		}
	}
	return nil
}

func runAccountModelAdd(accountID int64, providerID, model, displayName string) error {
	services, err := openAccountServices(accountID)
	if err != nil {
		return err
	}
	defer services.Close()
	if _, ok, _ := services.db.GetAccountProvider(accountID, providerID); !ok {
		return fmt.Errorf("账号 %d 尚未配置服务商 %s", accountID, providerID)
	}
	if _, err := services.db.AddAccountModel(accountID, providerID, model, displayName, "manual"); err != nil {
		return err
	}
	fmt.Printf("账号 %d 已添加模型 %s/%s。\n", accountID, providerID, model)
	return nil
}

func runAccountModelRemove(accountID int64, providerID, model string) error {
	services, err := openAccountServices(accountID)
	if err != nil {
		return err
	}
	defer services.Close()
	if err := services.db.RemoveAccountModel(accountID, providerID, model); err != nil {
		return err
	}
	fmt.Printf("账号 %d 已删除模型 %s/%s。\n", accountID, providerID, model)
	return nil
}

func runAccountModelUse(accountID int64, providerID, model string) error {
	services, err := openAccountServices(accountID)
	if err != nil {
		return err
	}
	defer services.Close()
	if _, err := services.db.AddAccountModel(accountID, providerID, model, model, "manual"); err != nil {
		return err
	}
	if err := services.db.SetAccountModelSelection(accountID, providerID, model); err != nil {
		return err
	}
	fmt.Printf("账号 %d 的服务商 %s 已选择模型 %s。\n", accountID, providerID, model)
	return nil
}

func listAccountProviderModels(ctx context.Context, services *accountServices, providerID, chatEndpoint string) ([]provider.Model, vault.Material, error) {
	material, ok, err := services.db.GetAccountSecretRaw(services.account.ID, providerID)
	if err != nil {
		return nil, vault.Material{}, err
	}
	if !ok {
		return nil, vault.Material{}, errors.New("尚未配置 API Key")
	}
	apiKey, err := services.vault.Decrypt(services.account.ID, providerID, material)
	if err != nil {
		return nil, material, err
	}
	chosen, _ := services.catalog.Lookup(providerID)
	modelsURL, err := services.catalog.ModelsURLFor(providerID, chatEndpoint)
	if err != nil {
		return nil, material, err
	}
	models, err := provider.ListModels(ctx, chosen.Protocol, modelsURL, apiKey)
	return models, material, err
}

func protocolLabel(protocol string) string {
	if protocol == provider.ProtocolAnthropic {
		return "Anthropic 原生"
	}
	return "OpenAI 兼容"
}
