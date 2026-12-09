package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/fastclaw-ai/weclaw/internal/envcheck"
)

// B6：`weclaw wizard` 的环境依赖修复段。
//
// 这一段只做三件事：把 internal/envcheck 那张表打到屏幕上、按用户的选择调用表里注册的
// Apply、如实回执。判定与文案一律不在这个文件里另写一套——否则同一个"缺不缺"会有两个答案。

// fixChoice 是修复段对一项的处置。
type fixChoice int

const (
	choiceSkip fixChoice = iota
	choiceFix
)

// errNeedsRoot 是"权限不够、本项没执行"的可判别错误（不是失败，不能算进 failed 计数）。
var errNeedsRoot = errors.New(envcheck.OutcomeNeedRoot)

// envFixDeps 把修复段做成可注入的流程：Choose／Apply 在测试里换成计数针，
// 生产里换成读 stdin 与表内注册的真正动作。
type envFixDeps struct {
	In      envcheck.Input
	Out     io.Writer
	Choose  func(row envcheck.Row) fixChoice
	Apply   func(item envcheck.Item, in envcheck.Input) error
	OnlyIDs []string
}

// envFixOptions 是命令行传进修复段的开关（--yes 全默认、--only 只处理点名项）。
type envFixOptions struct {
	Yes  bool
	Only []string
}

// selectRows 按 --only 过滤，保持表的原始顺序与原始编号。
// 认不出的 ID 必须报错：静默丢掉一个拼错的项＝用户以为修过了。
func selectRows(rows []envcheck.Row, only []string) ([]envcheck.Row, error) {
	wanted := make([]string, 0, len(only))
	for _, id := range only {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			wanted = append(wanted, trimmed)
		}
	}
	if len(wanted) == 0 {
		return rows, nil
	}
	known := make(map[string]bool, len(rows))
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		known[row.Item.ID] = true
		ids = append(ids, row.Item.ID)
	}
	for _, id := range wanted {
		if !known[id] {
			return nil, fmt.Errorf("没有这个环境依赖项：%s（可选：%s）", id, strings.Join(ids, "、"))
		}
	}
	out := make([]envcheck.Row, 0, len(wanted))
	for _, row := range rows {
		for _, id := range wanted {
			if row.Item.ID == id {
				out = append(out, row)
				break
			}
		}
	}
	return out, nil
}

// runEnvFixFlow 是修复段主体：已安装项一律不问、不执行（计数针钉住这个 0）。
func runEnvFixFlow(d envFixDeps) error {
	rows, err := selectRows(envcheck.Rows(d.In), d.OnlyIDs)
	if err != nil {
		return err
	}
	fixed, skipped, blocked, failed := 0, 0, 0, 0
	for _, row := range rows {
		if _, err := fmt.Fprintln(d.Out, row.Text); err != nil {
			return err
		}
		if !row.Actionable {
			// 已就绪＝"已安装，跳过"；不适用（如 Windows 无 systemd）不催用户，也不谎报已装。
			if row.Finding.Status == envcheck.StatusReady {
				if _, err := fmt.Fprintf(d.Out, "    %s\n", envcheck.OutcomeInstalledSkip); err != nil {
					return err
				}
			}
			skipped++
			continue
		}
		if d.Choose(row) != choiceFix {
			if _, err := fmt.Fprintf(d.Out, "    %s\n", envcheck.OutcomeSkipped); err != nil {
				return err
			}
			skipped++
			continue
		}
		if row.Item.Fix.Mode != envcheck.FixAuto {
			// 表里此项只给了指向（如 Key 只能用户在微信里填），没有可代做的动作。
			if _, err := fmt.Fprintf(d.Out, "    %s\n", envcheck.OutcomeGuideOnly); err != nil {
				return err
			}
			skipped++
			continue
		}
		if err := d.Apply(row.Item, d.In); err != nil {
			line := envcheck.OutcomeFailedPrefix + err.Error()
			needRoot := errors.Is(err, errNeedsRoot)
			if needRoot {
				line = err.Error()
				blocked++
			} else {
				failed++
			}
			if _, werr := fmt.Fprintf(d.Out, "    %s\n", line); werr != nil {
				return werr
			}
			continue
		}
		if _, err := fmt.Fprintf(d.Out, "    %s\n", envcheck.OutcomeDone); err != nil {
			return err
		}
		fixed++
	}
	_, err = fmt.Fprintf(d.Out, "环境修复：代做 %d 项，跳过 %d 项，待授权 %d 项，失败 %d 项\n", fixed, skipped, blocked, failed)
	return err
}

// applyEnvcheckFix 是生产唯一的执行入口：写动作只存在于 envcheck 的 Apply 实现里。
// privileged 由调用方现读传入（不在这里查 uid）——否则单测只能按构建机的身份漂移。
func applyEnvcheckFix(item envcheck.Item, in envcheck.Input, privileged bool) error {
	if item.Fix.Apply == nil {
		return fmt.Errorf("%s 在表里没接修复动作（该项应只给指向）", item.ID)
	}
	if item.NeedsRoot && !privileged {
		return fmt.Errorf("%w", errNeedsRoot)
	}
	return item.Fix.Apply(in)
}

// wizardRunsAsRoot 决定"需 root 的项"能不能真跑。Windows 上向导本来就跑在有权限的
// 用户态、且服务类项目在表里判"不适用"，所以不拦。
func wizardRunsAsRoot() bool {
	if runtime.GOOS == "windows" {
		return true
	}
	return os.Geteuid() == 0
}

// promptFixChoice 打印选择行并读一个 1／2。读不到输入一律按跳过——
// 拿"没听见"当"同意装包"是绝不能犯的错。
func promptFixChoice(out io.Writer, reader *bufio.Reader, row envcheck.Row) fixChoice {
	verb := "按指引处理"
	if row.Item.Fix.Mode == envcheck.FixAuto {
		verb = "1 代做"
	}
	if _, err := fmt.Fprintf(out, "    选 1＝%s，2＝跳过（回车＝跳过）：", verb); err != nil {
		return choiceSkip
	}
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		return choiceSkip
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "1", "y", "yes":
		return choiceFix
	default:
		return choiceSkip
	}
}

// runEnvFixSegment 是向导主流程进入修复段的**唯一**入口（--yes 不问、--only 只处理点名项）。
// d 里没填的动作在这里填生产实现：Out＝标准输出、Choose＝envChooser、
// Apply＝applyEnvcheckFix（表内注册的真正写动作）。测试把 Choose／Apply 换成计数针，
// 就能断言"走向导时这一段确实被执行了"——短路本函数体 ⇒ 计数归零 ⇒ 针红（§四七六 N2）。
func runEnvFixSegment(d envFixDeps, reader *bufio.Reader, opts envFixOptions) error {
	if d.Out == nil {
		d.Out = os.Stdout
	}
	if d.Choose == nil {
		d.Choose = envChooser(d.Out, reader, opts.Yes)
	}
	if d.Apply == nil {
		d.Apply = func(item envcheck.Item, in envcheck.Input) error {
			return applyEnvcheckFix(item, in, wizardRunsAsRoot())
		}
	}
	if d.OnlyIDs == nil {
		d.OnlyIDs = opts.Only
	}
	return runEnvFixFlow(d)
}

// envChooser 是 Choose 的生产实现：--yes 时每项取默认动作（代做），否则逐项问。
func envChooser(out io.Writer, reader *bufio.Reader, yes bool) func(envcheck.Row) fixChoice {
	return func(row envcheck.Row) fixChoice {
		if yes {
			return choiceFix
		}
		return promptFixChoice(out, reader, row)
	}
}
