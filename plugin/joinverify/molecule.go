package joinverify

// 分子数据：来自 PubChem 的 2D SDF（record_type=2d），构建时抓取后固化到这里，
// 运行时不联网。每个条目包含原子（元素 + 2D 坐标）、键（原子下标 + 键级）
// 以及预计算出的手性碳下标。
//
// 数据来源：https://pubchem.ncbi.nlm.nih.gov/rest/pug/compound/cid/{cid}/SDF?record_type=2d
// 筛选规则：sp3 碳（度为 4）且四个邻居的子图签名互不相同（近似手性碳判定），
// 保留手性碳 2~8 个的分子。

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

//go:embed molecules.json.gz
var moleculesGZ []byte

type atom struct {
	E string  `json:"e"`
	X float32 `json:"x"`
	Y float32 `json:"y"`
}

type bond struct {
	A     int
	B     int
	Order int
}

type molecule struct {
	Name   string   `json:"name"`
	Atoms  []atom   `json:"atoms"`
	Bonds  [][3]int `json:"bonds"`
	Chiral []int    `json:"chiral"`
	bonds  []bond
}

var (
	molecules []molecule
	molOnce   sync.Once
	molErr    error
)

// loadMolecules 解压并解析内嵌分子库（首次出题时才做，别拖慢启动）。
func loadMolecules() error {
	molOnce.Do(func() {
		molErr = parseMolecules()
	})
	return molErr
}

func parseMolecules() error {
	zr, err := gzip.NewReader(bytes.NewReader(moleculesGZ))
	if err != nil {
		return fmt.Errorf("解压内嵌分子库: %w", err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		return fmt.Errorf("读取内嵌分子库: %w", err)
	}
	if err := json.Unmarshal(raw, &molecules); err != nil {
		return fmt.Errorf("解析内嵌分子库: %w", err)
	}
	for i := range molecules {
		m := &molecules[i]
		m.bonds = make([]bond, 0, len(m.Bonds))
		for _, b := range m.Bonds {
			m.bonds = append(m.bonds, bond{A: b[0], B: b[1], Order: b[2]})
		}
	}
	return nil
}

// moleculeCount 返回题库大小（测试与 /入群验证状态 用）。
func moleculeCount() int {
	_ = loadMolecules()
	return len(molecules)
}
